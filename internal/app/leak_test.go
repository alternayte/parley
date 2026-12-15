package app_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
)

// The leak suite of §24.5 (SCN-SEC-001, SCN-DSC-017). It runs in process against a real node over HTTP and
// WebSocket: the fault pass needs the resolver's fault injector. The remote content pass runs in the browser
// (tests/e2e).

// leakOp is one entry of the crawl list. Ops that change or end the channel run in the final step.
type leakOp struct {
	crawl func(lc *leakChannel, v *leakViewer) []leakCall
	final bool
}

type leakCall struct {
	method, path string
	body         any
}

// crawlList names every user-callable operation of the OpenAPI document (x-parley-caller app or user). The
// architecture test fails when an operation is missing.
var crawlList = map[string]leakOp{
	"listChannelTypes":       {crawl: get("/v1/channel-types")},
	"getChannelTypeDefaults": {crawl: get("/v1/channel-types-defaults")},
	"getChannelType": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"GET", "/v1/channel-types/" + lc.typ, nil}}
	}},
	"listChannels":       {crawl: get("/v1/channels")},
	"getChannel":         {crawl: chPath("GET", "", nil)},
	"listChannelMembers": {crawl: chPath("GET", "/members", nil)},
	"getHistory":         {crawl: chPath("GET", "/messages?limit=100", nil)},
	"getMessage": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, id := range lc.messageIDs() {
			out = append(out, leakCall{"GET", "/v1/messages/" + id, nil})
		}
		return out
	}},
	"listReplies": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, id := range lc.parents {
			out = append(out, leakCall{"GET", "/v1/messages/" + id + "/replies", nil})
		}
		return out
	}},
	"getInbox": {crawl: get("/v1/inbox")},
	"getMe":    {crawl: get("/v1/me")},
	"searchMessages": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"GET", "/v1/search?query=note", nil}, {"GET", "/v1/search?query=secret&cid=" + url.QueryEscape(lc.cid), nil}}
	}},
	"sync": {crawl: func(lc *leakChannel, v *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/sync", map[string]any{"channel_cids": []string{lc.cid}, "cursor": v.cursor}}}
	}},
	"downloadFile": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, id := range lc.uploads {
			out = append(out, leakCall{"GET", "/v1/uploads/" + id, nil})
		}
		return out
	}},
	"getUploadReport": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, id := range lc.uploads {
			out = append(out, leakCall{"GET", "/v1/uploads/" + id + "/report", nil})
		}
		return out
	}},
	"listPolicyPresets":   {crawl: get("/v1/policy-presets")},
	"listPolicyTemplates": {crawl: get("/v1/policy-templates")},
	"getPolicyTemplate": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"GET", "/v1/policy-templates/" + lc.template, nil}}
	}},
	"listPolicyVersions": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"GET", "/v1/policy-templates/" + lc.template + "/versions", nil}}
	}},
	"getPolicyVersion": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"GET", "/v1/policy-templates/" + lc.template + "/versions/1", nil}}
	}},
	"validatePolicy": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/policy-templates/validate", map[string]any{"definition": lc.def}}}
	}},
	// The session sends these; the crawl repeats them with the viewer's own token.
	"sendMessage": {crawl: chPath("POST", "/messages", map[string]any{"text": "crawl note"})},
	"updateMessage": {crawl: func(lc *leakChannel, v *leakViewer) []leakCall {
		return []leakCall{{"PATCH", "/v1/messages/" + lc.first, map[string]any{"text": "crawl edit"}}}
	}},
	"deleteMessage": {crawl: func(lc *leakChannel, v *leakViewer) []leakCall {
		return []leakCall{{"DELETE", "/v1/messages/" + lc.first, nil}}
	}},
	"addReaction": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/messages/" + lc.first + "/reactions", map[string]any{"type": "crawl"}}}
	}},
	"removeReaction": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"DELETE", "/v1/messages/" + lc.first + "/reactions?type=crawl", nil}}
	}},
	"markRead":    {crawl: chPath("POST", "/read", map[string]any{})},
	"hideChannel": {crawl: chPath("POST", "/hide", map[string]any{})},
	"showChannel": {crawl: chPath("POST", "/show", nil)},
	"signChannel": {final: true, crawl: chPath("POST", "/sign", nil)}, // a signature reveals the signer: the model records it
	"uploadFile":  {crawl: nil},                                       // the session uploads as each member; its answers are checked like the crawl's
	"mute": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/mutes", map[string]any{"cid": lc.cid}}}
	}},
	"unmute": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"DELETE", "/v1/mutes?cid=" + url.QueryEscape(lc.cid), nil}}
	}},
	"block": {crawl: func(lc *leakChannel, v *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/blocks", map[string]any{"user_id": string(lc.outsider)}}}
	}},
	"unblock": {crawl: func(lc *leakChannel, v *leakViewer) []leakCall {
		return []leakCall{{"DELETE", "/v1/blocks?user_id=" + string(lc.outsider), nil}}
	}},
	"createChannel": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		ms := []map[string]any{}
		for _, m := range lc.members {
			ms = append(ms, map[string]any{"user_id": string(m.id)})
		}
		return []leakCall{{"POST", "/v1/channels", map[string]any{"type": lc.typ, "members": ms}}}
	}},
	"updateChannel": {crawl: chPath("PATCH", "", map[string]any{"name": "crawl"})},
	"addChannelMembers": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"POST", lc.path() + "/members", map[string]any{"members": []map[string]any{{"user_id": string(lc.outsider)}}}}}
	}},
	"setChannelMemberRole": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, m := range lc.members {
			out = append(out, leakCall{"PATCH", lc.path() + "/members/" + string(m.id), map[string]any{"channel_role": "member"}})
		}
		return out
	}},
	"setChannelMemberParty": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, m := range lc.members {
			out = append(out, leakCall{"PUT", lc.path() + "/members/" + string(m.id) + "/party", map[string]any{"party": m.party}})
		}
		return out
	}},
	"upgradeChannelPolicy": {crawl: chPath("POST", "/policy/upgrade", map[string]any{})},
	"moveChannelStage":     {crawl: chPath("POST", "/stage", map[string]any{"stage": "unknown-stage"})},
	"removeChannelMember": {final: true, crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, m := range lc.members {
			out = append(out, leakCall{"DELETE", lc.path() + "/members/" + string(m.id), nil})
		}
		return out
	}},
	"truncateChannel":     {final: true, crawl: chPath("POST", "/truncate", map[string]any{})},
	"deleteChannel":       {final: true, crawl: chPath("DELETE", "", nil)},
	"verifyRecordChannel": {crawl: chPath("GET", "/record/verify", nil)},
	"getMessageRevisions": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, id := range lc.messageIDs() {
			out = append(out, leakCall{"GET", "/v1/messages/" + id + "/revisions", nil})
		}
		return out
	}},
	"setChannelLegalHold":     {crawl: chPath("POST", "/legal-hold", map[string]any{"reason": "crawl"})},
	"releaseChannelLegalHold": {crawl: chPath("DELETE", "/legal-hold", map[string]any{})},
	"listErasureRequests":     {crawl: get("/v1/erasure-requests")},
	// A member asks for an export itself (refused); the crawl then captures the export as that member (SCN-SEC-005).
	"exportChannel":              {crawl: chPath("POST", "/export", map[string]any{"view": "full"})},
	"listNotifications":          {crawl: get("/v1/notifications?limit=100")},
	"markNotificationsSeen":      {crawl: fixedCall("POST", "/v1/notifications/seen", map[string]any{"all": true})},
	"markNotificationsRead":      {crawl: fixedCall("POST", "/v1/notifications/read", map[string]any{"all": true})},
	"deleteNotification":         {crawl: fixedCall("DELETE", "/v1/notifications/00000000-0000-4000-8000-000000000000", nil)},
	"getNotificationPreferences": {crawl: get("/v1/notification-preferences")},
	"registerDevice": {crawl: func(_ *leakChannel, v *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/devices", map[string]any{"kind": "fcm", "token": pushToken(v.id)}}}
	}},
	"setNotifyLevel": {crawl: chPath("PUT", "/notify-level", map[string]any{"level": "all"})},
	"listDevices":    {crawl: get("/v1/devices")},
	"getWebPushKey":  {crawl: get("/v1/push/webpush-key")},
	"removeDevice":   {crawl: fixedCall("DELETE", "/v1/devices/00000000-0000-4000-8000-000000000000", nil)},
	"setNotificationPreferences": {crawl: fixedCall("PUT", "/v1/notification-preferences", map[string]any{"preferences": []map[string]any{
		{"category": "review", "in_app": true, "push": false, "email": true}}})},
	"flagMessage": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/flags", map[string]any{"message_id": lc.first, "reason": "crawl"}}}
	}},
	"reportUser": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		var out []leakCall
		for _, m := range lc.members {
			out = append(out, leakCall{"POST", "/v1/reports", map[string]any{"user_id": string(m.id), "cid": lc.cid, "reason": "crawl"}})
		}
		return out
	}},
	"banUser": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"POST", "/v1/bans", map[string]any{"user_id": string(lc.outsider), "cid": lc.cid}}}
	}},
	"unbanUser": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		return []leakCall{{"DELETE", "/v1/bans?user_id=" + string(lc.outsider) + "&cid=" + url.QueryEscape(lc.cid), nil}}
	}},
	"getExport": {crawl: func(lc *leakChannel, _ *leakViewer) []leakCall {
		lc.mu.Lock()
		defer lc.mu.Unlock()
		var out []leakCall
		for _, id := range lc.exports {
			out = append(out, leakCall{"GET", "/v1/exports/" + id, nil})
		}
		return out
	}},
}

// leakEvents lists every event type of Appendix C.3 and the socket frames. The session makes each one that a
// route makes in this slice; the others have no emitter yet.
var leakEvents = map[string]string{
	string(events.MessageNew): "send", string(events.MessageUpdated): "edit and preview", string(events.MessageDeleted): "delete",
	string(events.MessageRead): "markRead", string(events.ReactionNew): "addReaction", string(events.ReactionDeleted): "removeReaction",
	string(events.ChannelCreated): "createChannel", string(events.ChannelUpdated): "updateChannel",
	string(events.ChannelDeleted): "deleteChannel", string(events.ChannelTruncated): "truncateChannel",
	string(events.ChannelHidden): "hideChannel", string(events.ChannelVisible): "showChannel",
	string(events.ChannelStageChanged): "moveChannelStage and signChannel", string(events.MemberAdded): "addChannelMembers",
	string(events.MemberRemoved): "removeChannelMember", string(events.MemberUpdated): "setChannelMemberRole",
	string(events.UserPresenceChanged): "connect and disconnect", string(events.UserUpdated): "updateUser",
	string(events.UserBanned): "a channel ban in the session", string(events.UserUnbanned): "the unban in the session",
	string(events.UserDeleted): "webhook and bridge only: handles webhooks never get user events", string(events.NotificationNew): "createNotifications in the session",
	string(events.FlagNew):                   "webhook and bridge only: flags in the session, the handles webhook capture",
	string(events.ReportNew):                 "webhook and bridge only: reports in the session, the handles webhook capture",
	string(events.NotificationPushRequested): "full webhooks and bridges only (§13.4)", string(events.NotificationEmailRequested): "full webhooks and bridges only (§13.4)",
	string(events.ChannelLegalHoldChanged): "webhook and bridge only: the handles webhook capture", string(events.WebhookTest): "test call: no person in it",
	string(events.NotificationRead): "markNotificationsRead", string(events.NotificationDeleted): "group_key replaces in the session",
	"typing.start": "socket", "typing.stop": "socket", "connection.ok": "socket", "seq.skip": "restricted messages",
}

func get(path string) func(*leakChannel, *leakViewer) []leakCall {
	return func(*leakChannel, *leakViewer) []leakCall { return []leakCall{{"GET", path, nil}} }
}

func fixedCall(method, path string, body any) func(*leakChannel, *leakViewer) []leakCall {
	return func(*leakChannel, *leakViewer) []leakCall { return []leakCall{{method, path, body}} }
}

func chPath(method, suffix string, body any) func(*leakChannel, *leakViewer) []leakCall {
	return func(lc *leakChannel, _ *leakViewer) []leakCall { return []leakCall{{method, lc.path() + suffix, body}} }
}

func TestLeakSuiteCoversEveryRouteAndEvent(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Caller      string `json:"x-parley-caller"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, ops := range doc.Paths {
		for _, op := range ops {
			if _, ok := crawlList[op.OperationID]; (op.Caller == "app" || op.Caller == "user") && !ok {
				t.Errorf("the user-callable operation %s is not in the leak suite's crawl list", op.OperationID)
			}
		}
	}
	src, err := os.ReadFile("../events/events.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`Kind = "([a-z_.]+)"`).FindAllStringSubmatch(string(src), -1) {
		if _, ok := leakEvents[m[1]]; !ok {
			t.Errorf("the event type %s is not in the leak suite's event list", m[1])
		}
	}
}

type leakMember struct {
	id      ids.UserID
	tok     string
	party   string
	offline bool // no socket: the member gets pushes (§13.2)
}

type leakViewer struct {
	leakMember
	c      *client
	cursor string
	ws     *websocket.Conn
}

type restricted struct {
	tok      string
	sender   ids.UserID
	audience []string
}

type leakChannel struct {
	preset, typ, cid, template string
	def                        *disclosure.Definition
	members                    []leakMember
	viewers                    map[ids.UserID]*leakViewer
	outsider                   ids.UserID

	mu         sync.Mutex
	stage      string
	signed     map[ids.UserID]bool
	restricted []restricted
	messages   []string
	parents    []string
	uploads    []string
	exports    []string
	recordType bool
	first      string
	fault      [2]ids.UserID // the fault pass: this viewer must see this subject as hidden
	phase      int
	frames     []leakFrame
	phases     []pushPhase
	hiddenPush bool // the channel type keeps push content mode hidden
}

// pushPhase is the time span of one phase (stage or signature) and what each offline member may not see in it. A
// push renders at send time, so the capture checks it against every phase whose span holds its arrival.
type pushPhase struct {
	from, to time.Time // to is zero for the current phase
	forbid   map[ids.UserID][]string
}

type leakFrame struct {
	viewer ids.UserID
	phase  int
	body   []byte
}

func (lc *leakChannel) path() string {
	typ, id, _ := strings.Cut(lc.cid, ":")
	return "/v1/channels/" + typ + "/" + id
}

func (lc *leakChannel) messageIDs() []string {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	return slices.Clone(lc.messages)
}

// forbidden returns the strings that viewer must not see: the canary of each member it sees below full, and the
// token of each restricted message outside its audience.
func (lc *leakChannel) forbidden(viewer ids.UserID) []string {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	return append(lc.forbiddenMembers(viewer), lc.forbiddenFaults(viewer)...)
}

// forbiddenMembers returns the canaries of the members that the viewer sees below full now. The caller holds mu.
func (lc *leakChannel) forbiddenMembers(viewer ids.UserID) []string {
	vp := lc.partyOf(viewer)
	var out []string
	for _, m := range lc.members {
		if m.id == viewer || lc.signed[m.id] {
			continue
		}
		if lc.def.Matrix[lc.stage][vp][m.party] != disclosure.Full {
			out = append(out, m.tok)
		}
	}
	return out
}

// forbiddenFaults returns the content of restricted messages outside the viewer's audience, and the canary of the
// fault pass subject. The caller holds mu.
func (lc *leakChannel) forbiddenFaults(viewer ids.UserID) []string {
	vp := lc.partyOf(viewer)
	var out []string
	for _, r := range lc.restricted {
		if r.sender != viewer && !slices.Contains(r.audience, vp) {
			out = append(out, r.tok)
		}
	}
	if lc.fault[0] == viewer {
		for _, m := range lc.members {
			if m.id == lc.fault[1] {
				out = append(out, m.tok)
			}
		}
	}
	return out
}

func (lc *leakChannel) partyOf(id ids.UserID) string {
	for _, m := range lc.members {
		if m.id == id {
			return m.party
		}
	}
	return ""
}

func token(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// check fails when a forbidden string appears in any byte of a body.
func (lc *leakChannel) check(t *testing.T, viewer ids.UserID, what string, body []byte) {
	t.Helper()
	for _, f := range lc.forbidden(viewer) {
		if strings.Contains(string(body), f) {
			t.Errorf("%s at stage %s: viewer %s (%s) sees %s in %s: %.400s", lc.preset, lc.stage, viewer, lc.partyOf(viewer), f, what, body)
		}
	}
}

type leakSuite struct {
	*reviewFixture
	t        *testing.T
	channels []*leakChannel
	jpeg     []byte
}

func newLeakSuite(t *testing.T, tunes ...func(*app.Server)) *leakSuite {
	rf := newReviewFixture(t, tunes...)
	ls := &leakSuite{reviewFixture: rf, t: t, jpeg: testkit.ExifJPEG(t)}
	outsider := ids.UserID("u_" + token("out"))
	ls.upsertUser(outsider, token("out"))
	for i, preset := range disclosure.PresetNames {
		tpl := rf.Server.must(http.StatusCreated, "POST", "/v1/policy-templates", map[string]any{"name": "leak-" + preset, "preset": preset}).JSON(t)
		typ := fmt.Sprintf("leak%d", i)
		// Every other preset runs in a record channel: subjects, encrypted content and exports take the same passes.
		record := i%2 == 1
		rf.Server.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": typ, "policy_template_id": tpl["id"], "record": record})
		// Two of every three presets show the sender and the text in pushes, so the capture sees names rendered
		// through the resolver; the rest keep the hidden default of policy channels (SI-19).
		hidden := i%3 == 0
		if !hidden {
			var ct struct{ Config map[string]any }
			rf.Server.must(http.StatusOK, "GET", "/v1/channel-types/"+typ, nil).Decode(t, &ct)
			ct.Config["push_content_mode"], ct.Config["push_template"] = "full", "{{sender}}: {{text}}"
			rf.Server.must(http.StatusOK, "PUT", "/v1/channel-types/"+typ, map[string]any{"config": ct.Config})
		}
		lc := &leakChannel{hiddenPush: hidden, preset: preset, typ: typ, cid: typ + ":c1", template: tpl["id"].(string), def: disclosure.Preset(preset), recordType: record,
			viewers: map[ids.UserID]*leakViewer{}, signed: map[ids.UserID]bool{}, outsider: outsider}
		lc.stage = lc.def.Stages[0]
		var ms []map[string]any
		for _, p := range lc.def.Parties {
			for range 2 { // two members in every party
				tok := token("lk")
				m := leakMember{id: ids.UserID("u_" + tok), tok: tok, party: p.Name}
				ls.upsertUser(m.id, tok)
				lc.members = append(lc.members, m)
				ms = append(ms, map[string]any{"user_id": string(m.id), "party": p.Name})
			}
		}
		// One offline member in every party, after the others: no socket, an FCM device, so it gets pushes.
		for _, p := range lc.def.Parties {
			tok := token("lk")
			m := leakMember{id: ids.UserID("u_" + tok), tok: tok, party: p.Name, offline: true}
			ls.upsertUser(m.id, tok)
			lc.members = append(lc.members, m)
			ms = append(ms, map[string]any{"user_id": string(m.id), "party": p.Name})
		}
		rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": typ, "id": "c1", "members": ms})
		for _, m := range lc.members {
			lc.viewers[m.id] = ls.viewer(lc, m)
			if m.offline {
				lc.viewers[m.id].c.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": pushToken(m.id)})
			}
		}
		lc.startPushPhase()
		ls.channels = append(ls.channels, lc)
	}
	return ls
}

func (ls *leakSuite) upsertUser(id ids.UserID, tok string) {
	ls.Server.must(http.StatusOK, "POST", "/v1/users", map[string]any{"users": []map[string]any{{
		"id": string(id), "name": "Leak " + tok, "image": "https://img.test/" + tok + ".png", "email": tok + "@acme.test",
		"custom": map[string]any{"t": tok}}}})
}

// viewer connects a member's socket and records every frame with the phase in which it arrived.
func (ls *leakSuite) viewer(lc *leakChannel, m leakMember) *leakViewer {
	t := ls.t
	tok, err := auth.SignUserToken(ls.Acme.Secret, m.id, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	v := &leakViewer{leakMember: m, c: ls.N.as(t, ls.Acme, tok)}
	if m.offline {
		return v
	}
	s := dialSocket(t, ls.N, "")
	s.send(map[string]string{"type": "auth", "api_key": ls.Acme.APIKey, "token": tok})
	ok := s.next(5 * time.Second)
	if ok["type"] != "connection.ok" {
		t.Fatalf("first frame %v", ok)
	}
	v.cursor, _ = ok["cursor"].(string)
	b, _ := json.Marshal(ok)
	lc.check(t, m.id, "connection.ok", b)
	v.ws = s.conn
	go func() {
		for {
			_, b, err := s.conn.Read(context.Background())
			if err != nil {
				return
			}
			lc.mu.Lock()
			lc.frames = append(lc.frames, leakFrame{viewer: m.id, phase: lc.phase, body: b})
			lc.mu.Unlock()
		}
	}()
	return v
}

// drain waits until no socket of the channel got a frame for a moment, then checks the frames of the phase.
func (lc *leakChannel) drain(t *testing.T) {
	t.Helper()
	last := -1
	for {
		time.Sleep(250 * time.Millisecond)
		lc.mu.Lock()
		n := len(lc.frames)
		lc.mu.Unlock()
		if n == last {
			break
		}
		last = n
	}
	lc.mu.Lock()
	frames := lc.frames
	lc.frames = nil
	lc.mu.Unlock()
	for _, f := range frames {
		lc.check(t, f.viewer, "a socket frame", f.body)
	}
}

func (lc *leakChannel) next(stage string, signer ids.UserID) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.phase++
	if stage != "" {
		lc.stage = stage
	}
	if signer != "" {
		lc.signed[signer] = true
	}
	lc.startPushPhase()
}

// startPushPhase ends the current push phase and starts one with the forbidden strings of now. The caller holds mu.
func (lc *leakChannel) startPushPhase() {
	now := time.Now()
	if n := len(lc.phases); n > 0 {
		lc.phases[n-1].to = now
	}
	p := pushPhase{from: now, forbid: map[ids.UserID][]string{}}
	for _, m := range lc.members {
		if m.offline {
			p.forbid[m.id] = lc.forbiddenMembers(m.id)
		}
	}
	lc.phases = append(lc.phases, p)
}

// pushForbidden returns what an offline member may not see in a push that arrived at a time: the canaries forbidden
// in every phase that could have rendered it, and restricted content outside the member's audience.
func (lc *leakChannel) pushForbidden(viewer ids.UserID, at time.Time) []string {
	const slack = 5 * time.Second // render to arrival, and the stage change after next
	lc.mu.Lock()
	defer lc.mu.Unlock()
	var out []string
	first := true
	for _, p := range lc.phases {
		if at.Before(p.from) || (!p.to.IsZero() && at.After(p.to.Add(slack))) {
			continue
		}
		if first {
			out, first = slices.Clone(p.forbid[viewer]), false
			continue
		}
		out = slices.DeleteFunc(out, func(s string) bool { return !slices.Contains(p.forbid[viewer], s) })
	}
	return append(out, lc.forbiddenFaults(viewer)...)
}

func (lc *leakChannel) record(id string, parent bool) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.messages = append(lc.messages, id)
	if parent {
		lc.parents = append(lc.parents, id)
	}
	if lc.first == "" {
		lc.first = id
	}
}

// session makes every event type that routes make in this slice, as the members of the channel.
func (ls *leakSuite) session(t *testing.T, lc *leakChannel) {
	server := ls.N.server(t, ls.Acme)
	send := func(v *leakViewer, body map[string]any) string {
		r := v.c.do("POST", lc.path()+"/messages", body)
		lc.check(t, v.id, "the send answer", r.Body)
		if r.Status != http.StatusOK {
			t.Fatalf("%s: %s sends %v: %d %s", lc.preset, v.id, body, r.Status, r.Body)
		}
		return r.JSON(t)["id"].(string)
	}
	var first string
	for i, m := range lc.members {
		v := lc.viewers[m.id]
		id := send(v, map[string]any{"text": "note " + token("n")})
		lc.record(id, i == 0)
		if i == 0 {
			first = id
		}
	}
	// Restricted messages: every audience option of every party.
	for _, p := range lc.def.Parties {
		for _, aud := range lc.def.Audiences[p.Name] {
			sender := lc.viewers[lc.firstOf(p.Name)]
			tok := token("sec")
			lc.mu.Lock()
			lc.restricted = append(lc.restricted, restricted{tok: tok, sender: sender.id, audience: append([]string{p.Name}, aud...)})
			lc.mu.Unlock()
			id := send(sender, map[string]any{"text": "secret " + tok, "audience": aud})
			lc.record(id, true)
			// A reply in the restricted thread, by a member of the audience.
			if replier := lc.firstOf(aud[0]); replier != "" {
				rid := send(lc.viewers[replier], map[string]any{"text": "reply " + token("r"), "parent_id": id})
				lc.record(rid, false)
			}
		}
	}
	a, b := lc.viewers[lc.members[1].id], lc.viewers[lc.members[2].id]
	lc.record(send(a, map[string]any{"text": "thread " + token("t"), "parent_id": first}), false)
	lc.record(send(b, map[string]any{"text": "quote " + token("q"), "quoted_message_id": first}), false)
	lc.record(send(b, map[string]any{"text": "see https://docs.test/a"}), false)
	for _, m := range lc.members {
		v := lc.viewers[m.id]
		for _, c := range []leakCall{
			{"POST", "/v1/messages/" + first + "/reactions", map[string]any{"type": "like"}},
			{"POST", lc.path() + "/read", map[string]any{}},
		} {
			r := v.c.do(c.method, c.path, c.body)
			lc.check(t, v.id, c.method+" "+c.path, r.Body)
		}
		ws := v.ws
		for _, typ := range []string{"typing.start", "typing.stop"} {
			if ws == nil {
				break
			}
			b, _ := json.Marshal(map[string]string{"type": typ, "cid": lc.cid})
			_ = ws.Write(context.Background(), websocket.MessageText, b)
		}
	}
	// An upload whose original name carries the uploader's canary.
	name := "notes-" + a.tok + ".jpg"
	if lc.def.NameGuard == "block" {
		name = "notes.jpg" // the name guard refuses the canary name; SCN-DSC-016 covers that
	}
	up := a.c.upload(lc.cid, name, ls.jpeg)
	lc.check(t, a.id, "the upload answer", up.Body)
	if up.Status != http.StatusOK {
		t.Fatalf("%s: upload %d %s", lc.preset, up.Status, up.Body)
	}
	upID := up.JSON(t)["id"].(string)
	lc.mu.Lock()
	lc.uploads = append(lc.uploads, upID)
	lc.mu.Unlock()
	lc.record(send(a, map[string]any{"text": "file", "attachments": []map[string]any{{"upload_id": upID}}, "confirm_name_guard": true}), false)
	// Edit, a reaction removal, a delete, a user update, a role change, hide and show.
	edited := send(a, map[string]any{"text": "draft " + token("d")})
	lc.record(edited, false)
	a.c.must(http.StatusOK, "PATCH", "/v1/messages/"+edited, map[string]any{"text": "edited " + token("e")})
	b.c.do("DELETE", "/v1/messages/"+first+"/reactions?type=like", nil)
	gone := send(b, map[string]any{"text": "gone " + token("g")})
	b.c.must(http.StatusOK, "DELETE", "/v1/messages/"+gone, nil)
	server.must(http.StatusOK, "PATCH", "/v1/users/"+string(a.id), map[string]any{"name": "Leak " + a.tok + " v2"})
	server.must(http.StatusOK, "PATCH", lc.path()+"/members/"+string(b.id), map[string]any{"channel_role": "moderator"})
	// A notification about the channel from each member as the actor, to every member (§13.1): the actor renders
	// through the channel view.
	all := make([]string, 0, len(lc.members))
	for _, m := range lc.members {
		all = append(all, string(m.id))
	}
	for i, m := range append(slices.Clone(lc.members), lc.members...) { // the second round replaces the first (group_key)
		server.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": all, "category": "review",
			"title": "Activity", "actor_user_id": string(m.id), "cid": lc.cid, "group_key": "g-" + strconv.Itoa(i%len(lc.members))})
	}
	// A flag of a message and a report of a member by each member, and a channel ban and unban: flag.new and
	// report.new reach the handles webhook, user.banned and user.unbanned reach the sockets (§14).
	for _, m := range lc.members {
		v := lc.viewers[m.id]
		r := v.c.do("POST", "/v1/flags", map[string]any{"message_id": first, "reason": "flag " + token("f")})
		lc.check(t, v.id, "the flag answer", r.Body)
		// The member reports the first other member as the member list shows them: a handle below full.
		var list struct {
			Members []struct {
				User struct {
					ID string `json:"id"`
				} `json:"user"`
			} `json:"members"`
		}
		ml := v.c.do("GET", lc.path()+"/members", nil)
		lc.check(t, v.id, "the member list", ml.Body)
		ml.Decode(t, &list)
		for _, o := range list.Members {
			if o.User.ID != string(v.id) && o.User.ID != "hidden" {
				r := v.c.do("POST", "/v1/reports", map[string]any{"user_id": o.User.ID, "cid": lc.cid, "reason": "report"})
				lc.check(t, v.id, "the report answer", r.Body)
				if r.Status != http.StatusCreated {
					t.Fatalf("%s: %s reports %s: %d %s", lc.preset, v.id, o.User.ID, r.Status, r.Body)
				}
				break
			}
		}
	}
	server.must(http.StatusNoContent, "POST", "/v1/bans", map[string]any{"user_id": string(b.id), "cid": lc.cid, "expires_in_s": 600})
	server.must(http.StatusNoContent, "DELETE", "/v1/bans?user_id="+string(b.id)+"&cid="+url.QueryEscape(lc.cid), nil)
	a.c.must(http.StatusNoContent, "POST", lc.path()+"/hide", map[string]any{})
	a.c.must(http.StatusNoContent, "POST", lc.path()+"/show", nil)
	server.must(http.StatusOK, "PATCH", lc.path(), map[string]any{"name": "renamed"})
}

func (lc *leakChannel) firstOf(party string) ids.UserID {
	for _, m := range lc.members {
		if m.party == party {
			return m.id
		}
	}
	return ""
}

// crawl calls every crawl-list operation as every member and checks each answer.
func (ls *leakSuite) crawl(t *testing.T, lc *leakChannel, final bool) {
	names := make([]string, 0, len(crawlList))
	for n := range crawlList {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, m := range lc.members {
		v := lc.viewers[m.id]
		for _, n := range names {
			op := crawlList[n]
			if op.crawl == nil || op.final != final {
				continue
			}
			for _, c := range op.crawl(lc, v) {
				if n == "signChannel" {
					lc.drain(t)
					if slices.Contains(lc.def.Signing, m.party) && !lc.signed[m.id] {
						lc.next("", m.id)
					}
				}
				var body []byte
				if c.method == "GET" && strings.HasPrefix(c.path, "/v1/uploads/") && !strings.HasSuffix(c.path, "/report") {
					_, body, _ = v.c.download(c.path)
				} else {
					body = v.c.do(c.method, c.path, c.body).Body
				}
				lc.check(t, v.id, n+" "+c.method+" "+c.path, body)
			}
		}
		if !final {
			ls.captureExport(t, lc, v)
		}
	}
}

// captureExport exports the channel as one member and checks every byte of every file (SCN-SEC-005).
func (ls *leakSuite) captureExport(t *testing.T, lc *leakChannel, v *leakViewer) {
	server := ls.N.server(t, ls.Acme)
	id, files := exportFiles(t, server, lc.path()+"/export?as_user="+string(v.id), map[string]any{"view": "member"})
	lc.mu.Lock()
	lc.exports = append(lc.exports, id)
	lc.mu.Unlock()
	for name, b := range files {
		lc.check(t, v.id, "export as member "+name, b)
	}
}

// The suite also captures exports as each member (SCN-SEC-005), every payload of a handles webhook and every push
// to the offline members (SCN-SEC-006) (§24.5 step 3).
func TestSCN_SEC_001_SCN_SEC_005_SCN_SEC_006_LeakSuite(t *testing.T) {
	t.Parallel()
	fk := newPushFakes(t)
	ls := newLeakSuite(t, fk.tune, func(s *app.Server) { s.Dispatcher.PushWindow = time.Nanosecond })
	ls.captureHandlesWebhook(t)
	ls.capturePush(t, fk)
	ls.captureEmail(t)
	for _, lc := range ls.channels {
		t.Run(lc.preset, func(t *testing.T) {
			t.Parallel()
			ls.bind(t, lc)
			server := ls.N.server(t, ls.Acme)
			ls.session(t, lc)
			lc.drain(t)
			ls.crawl(t, lc, false)
			lc.drain(t)
			for _, stage := range lc.def.Stages[1:] {
				lc.next(stage, "")
				server.must(http.StatusOK, "POST", lc.path()+"/stage", map[string]any{"stage": stage})
				lc.drain(t)
				ls.session(t, lc)
				lc.drain(t)
				ls.crawl(t, lc, false)
				lc.drain(t)
			}
			if len(lc.def.Signing) > 0 {
				signer := lc.viewers[lc.firstOf(lc.def.Signing[0])]
				lc.next("", signer.id)
				signer.c.must(http.StatusOK, "POST", lc.path()+"/sign", nil)
				lc.drain(t)
				ls.crawl(t, lc, false)
				lc.drain(t)
			}
			// A member joins, members leave, then the channel is truncated and deleted.
			server.must(http.StatusOK, "POST", lc.path()+"/members", map[string]any{"members": []map[string]any{
				{"user_id": string(lc.outsider), "party": lc.def.Parties[0].Name}}})
			lc.drain(t)
			ls.crawl(t, lc, true)
			lc.drain(t)
			ls.sendDigests(t)
			server.do("POST", lc.path()+"/truncate", map[string]any{})
			server.do("DELETE", lc.path(), nil)
			lc.drain(t)
		})
	}
}

// captureHandlesWebhook adds a webhook with disclosure handles for every event, delivered through QueueBox, and
// checks after the crawl that no payload holds the canary of any member: a handles webhook sees every person at
// most as an alias (REQ-INT-007, SI-02).
func (ls *leakSuite) captureHandlesWebhook(t *testing.T) {
	rcv := receiver.New()
	_, port := testkit.ListenAll(t, ls.N.S.Deliverer)
	testkit.StartQueueBox(t, ls.DBT, testkit.HostURL(port), testDeliverToken, nil)
	createHook(t, ls.Server, rcv.URL()+"/handles", map[string]any{"disclosure": "handles"})
	t.Cleanup(func() {
		defer rcv.Close()
		conn := dbtest.Conn(t, ls.DBT.AdminDSN)
		waitUntil(t, 3*time.Minute, func() bool {
			var pending int
			_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM queuebox.outbox WHERE topic LIKE 'deliver.%' AND state IN ('pending', 'processing')`).Scan(&pending)
			return pending == 0
		}, "the handles webhook deliveries do not finish")
		got := rcv.Requests("/handles")
		if len(got) < 100 {
			t.Fatalf("the handles webhook got %d calls; the crawl makes hundreds of events", len(got))
		}
		for _, q := range got {
			for _, lc := range ls.channels {
				for _, m := range lc.members {
					if strings.Contains(string(q.Body), m.tok) {
						t.Errorf("a handles webhook payload holds the canary of %s (%s): %.400s", m.id, lc.preset, q.Body)
					}
				}
			}
		}
		t.Logf("handles webhook capture: %d payloads checked", len(got))
	})
}

// captureEmail sets the instance SMTP settings to Mailpit and checks after the run that no digest to an offline
// member holds a canary that the member saw below full when it was rendered, or restricted content outside the
// member's audience; in a channel with the default content mode a digest shows no message text (SCN-SEC-006).
func (ls *leakSuite) captureEmail(t *testing.T) *testkit.Mailpit {
	mp := testkit.StartMailpit(t)
	admin := dashboardClient(t, ls.N, "ops@example.com", true)
	admin.must(http.StatusOK, "PUT", "/v1/admin/email-settings", map[string]any{"host": mp.SMTPHost, "port": mp.SMTPPort,
		"tls": "none", "from": "Acme <chat@acme.test>"})
	owners := map[string]*leakChannel{}
	for _, lc := range ls.channels {
		for _, m := range lc.members {
			owners[m.tok+"@acme.test"] = lc
		}
	}
	t.Cleanup(func() {
		got := mp.Messages(t, "")
		hidden := 0
		for _, m := range got {
			if len(m.To) != 1 || owners[m.To[0]] == nil {
				t.Errorf("a digest went to %v, no leak member", m.To)
				continue
			}
			lc := owners[m.To[0]]
			viewer := ids.UserID("u_" + strings.TrimSuffix(m.To[0], "@acme.test"))
			raw := mp.Raw(t, m.ID)
			for _, f := range lc.pushForbidden(viewer, m.Created) {
				for part, body := range map[string]string{"text": m.Text, "html": m.HTML, "source": raw} {
					if strings.Contains(body, f) {
						t.Errorf("%s: the digest to %s (%s) holds %s in its %s: %.400s", lc.preset, viewer, lc.partyOf(viewer), f, part, m.Text)
					}
				}
			}
			if lc.hiddenPush {
				hidden++
				if strings.Contains(m.Text, "note n") || strings.Contains(m.Text, "reply r") {
					t.Errorf("%s: a digest in hidden mode shows message text: %s", lc.preset, m.Text)
				}
			}
		}
		if len(got) < len(ls.channels) || hidden == 0 {
			t.Fatalf("the email capture got %d digests (%d in hidden mode) for %d channels", len(got), hidden, len(ls.channels))
		}
		t.Logf("email capture: %d digests checked, %d in hidden mode", len(got), hidden)
	})
	return mp
}

// sendDigests makes every pending digest due, queues the digests and waits until QueueBox delivered them.
func (ls *leakSuite) sendDigests(t *testing.T) {
	conn := dbtest.Conn(t, ls.DBT.AdminDSN)
	ctx := context.Background()
	// The rows lock in (app, user) order, the order of MarkPending, so a delivery still in flight cannot deadlock.
	if _, err := conn.Exec(ctx, `WITH due AS (SELECT app_id, user_id FROM parley.digest_state
		WHERE pending_since IS NOT NULL ORDER BY app_id, user_id FOR UPDATE)
		UPDATE parley.digest_state d SET pending_since = pending_since - interval '2 hours' FROM due
		WHERE d.app_id = due.app_id AND d.user_id = due.user_id`); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.N.S.SendDigests(ctx, ls.Acme.ID()); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, time.Minute, func() bool {
		var n int
		_ = conn.QueryRow(ctx, `SELECT count(*) FROM queuebox.outbox WHERE topic = 'deliver.email' AND state IN ('pending', 'processing')`).Scan(&n)
		return n == 0
	}, "the digests are not delivered")
}

// pushToken is the FCM token of a member's device: the capture finds the member from it.
func pushToken(id ids.UserID) string { return "pt-" + string(id) }

// capturePush points push delivery at the fake FCM and checks after the run that no push to an offline member holds
// a canary that the member saw below full when the push was rendered, or restricted content outside the member's
// audience; in a channel with the default content mode every message push shows the hidden text (SCN-SEC-006).
func (ls *leakSuite) capturePush(t *testing.T, fk *pushFakes) {
	fk.providers(t, ls.Server)
	owners := map[string]*leakChannel{}
	for _, lc := range ls.channels {
		for _, m := range lc.members {
			owners[pushToken(m.id)] = lc
		}
	}
	t.Cleanup(func() {
		conn := dbtest.Conn(t, ls.DBT.AdminDSN)
		last := -1
		waitUntil(t, 3*time.Minute, func() bool {
			var pending int
			_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM queuebox.outbox WHERE topic = 'deliver.push' AND state IN ('pending', 'processing')`).Scan(&pending)
			n := len(fk.FCM.Deliveries())
			done := pending == 0 && n == last
			last = n
			return done
		}, "the push deliveries do not finish")
		got := fk.FCM.Deliveries()
		messages, hiddenSeen := 0, 0
		for _, d := range got {
			tok, _ := d.Message["token"].(string)
			lc := owners[tok]
			if lc == nil {
				t.Errorf("a push went to a token of no leak member: %s", tok)
				continue
			}
			viewer := ids.UserID(strings.TrimPrefix(tok, "pt-"))
			for _, f := range lc.pushForbidden(viewer, d.At) {
				if strings.Contains(string(d.Body), f) {
					t.Errorf("%s: a push to %s (%s) holds %s: %.400s", lc.preset, viewer, lc.partyOf(viewer), f, d.Body)
				}
			}
			data, _ := d.Message["data"].(map[string]any)
			n, _ := d.Message["notification"].(map[string]any)
			if data["message_id"] == nil || n == nil {
				continue
			}
			messages++
			if lc.hiddenPush {
				hiddenSeen++
				if body, _ := n["body"].(string); !strings.HasPrefix(body, "New message in ") {
					t.Errorf("%s: the default push text of a policy channel is %q, not the hidden text", lc.preset, body)
				}
			}
		}
		if messages < 50 || hiddenSeen == 0 {
			t.Fatalf("the push capture got %d message pushes (%d in hidden mode); the run sends hundreds", messages, hiddenSeen)
		}
		t.Logf("push capture: %d payloads checked, %d message pushes, %d in hidden mode", len(got), messages, hiddenSeen)
	})
}

// bind points the clients of a channel's members at a subtest, so that their failures end that subtest.
func (ls *leakSuite) bind(t *testing.T, lc *leakChannel) {
	for _, v := range lc.viewers {
		c := *v.c
		c.t = t
		v.c = &c
	}
}

// The fault pass (§24.5 step 5): a resolver error for one pair renders that subject hidden to that viewer.
func TestSCN_SEC_001_FaultPass(t *testing.T) {
	t.Parallel()
	ls := newLeakSuite(t)
	for _, lc := range ls.channels {
		viewer, subject := lc.fullPair()
		if viewer == "" {
			continue
		}
		lc.drain(t)
		disclosure.SetFault(ids.CID(lc.cid), viewer, subject)
		// Under the fault, the subject's canary is forbidden to the viewer.
		lc.mu.Lock()
		lc.fault = [2]ids.UserID{viewer, subject}
		lc.mu.Unlock()
		ls.session(t, lc)
		lc.drain(t)
		ls.crawl(t, lc, false)
		lc.drain(t)
		h := lc.viewers[viewer].c.must(http.StatusOK, "GET", lc.path()+"/messages?limit=100", nil)
		if !strings.Contains(string(h.Body), `"level":"hidden"`) {
			t.Errorf("%s: under the fault, %s does not see %s as hidden", lc.preset, viewer, subject)
		}
		disclosure.SetFault("", "", "")
	}
}

// fullPair returns a viewer and another member of a different party that the viewer sees at full.
func (lc *leakChannel) fullPair() (ids.UserID, ids.UserID) {
	for _, v := range lc.members {
		for _, s := range lc.members {
			if v.party != s.party && lc.def.Matrix[lc.stage][v.party][s.party] == disclosure.Full {
				return v.id, s.id
			}
		}
	}
	return "", ""
}

var volatile = regexp.MustCompile(`"(id|seq|created_at|updated_at|request_id|cursor|last_read_at|last_message_at|members_version|\$schema)":("[^"]*"|[0-9]+)`)

// normalize removes request IDs, times and generated IDs, and replaces the ID under test.
func normalize(body []byte, id string) string {
	s := strings.ReplaceAll(string(body), id, "<ID>")
	return volatile.ReplaceAllString(s, `"$1":"-"`)
}

// SCN-DSC-017: an input that takes a user reference answers the same for a member that the caller sees below
// full and for a user who is not a member.
func TestSCN_DSC_017_OraclePass(t *testing.T) {
	t.Parallel()
	ls := newLeakSuite(t)
	for _, lc := range ls.channels {
		viewer, subject := lc.belowFullPair()
		if viewer == "" {
			continue
		}
		v := lc.viewers[viewer]
		first := v.c.must(http.StatusOK, "POST", lc.path()+"/messages", map[string]any{"text": "anchor"}).JSON(t)["id"].(string)
		inputs := []func(id string) leakCall{
			func(id string) leakCall { return leakCall{"GET", "/v1/channels?member=" + id, nil} },
			func(id string) leakCall { return leakCall{"GET", "/v1/search?query=anchor&user_id=" + id, nil} },
			func(id string) leakCall {
				return leakCall{"GET", "/v1/search?query=anchor&cid=" + url.QueryEscape(lc.cid) + "&user_id=" + id, nil}
			},
			func(id string) leakCall {
				return leakCall{"POST", lc.path() + "/messages", map[string]any{"text": "ping", "mentions": []string{id}}}
			},
			func(id string) leakCall {
				return leakCall{"POST", lc.path() + "/members", map[string]any{"members": []map[string]any{{"user_id": id}}}}
			},
			func(id string) leakCall { return leakCall{"DELETE", lc.path() + "/members/" + id, nil} },
			func(id string) leakCall {
				return leakCall{"PATCH", lc.path() + "/members/" + id, map[string]any{"channel_role": "member"}}
			},
			func(id string) leakCall {
				return leakCall{"PUT", lc.path() + "/members/" + id + "/party", map[string]any{"party": lc.def.Parties[0].Name}}
			},
			func(id string) leakCall {
				return leakCall{"POST", "/v1/messages/" + first + "/reactions", map[string]any{"type": "x", "user_id": id}}
			},
			func(id string) leakCall {
				return leakCall{"DELETE", "/v1/messages/" + first + "/reactions?type=x&user_id=" + id, nil}
			},
			func(id string) leakCall { return leakCall{"POST", "/v1/mutes", map[string]any{"user_id": id}} },
			func(id string) leakCall { return leakCall{"DELETE", "/v1/mutes?user_id=" + id, nil} },
			func(id string) leakCall { return leakCall{"POST", "/v1/blocks", map[string]any{"user_id": id}} },
			func(id string) leakCall { return leakCall{"DELETE", "/v1/blocks?user_id=" + id, nil} },
			func(id string) leakCall { return leakCall{"GET", lc.path() + "?as_user=" + id, nil} },
			func(id string) leakCall {
				return leakCall{"POST", "/v1/channels", map[string]any{"type": lc.typ, "id": "o" + token(""), "members": []map[string]any{{"user_id": id}}}}
			},
			func(id string) leakCall {
				return leakCall{"POST", "/v1/reports", map[string]any{"user_id": id, "cid": lc.cid, "reason": "oracle"}}
			},
			func(id string) leakCall {
				return leakCall{"POST", "/v1/bans", map[string]any{"user_id": id, "cid": lc.cid}}
			},
			func(id string) leakCall {
				return leakCall{"DELETE", "/v1/bans?user_id=" + id + "&cid=" + url.QueryEscape(lc.cid), nil}
			},
		}
		// The viewer holds ban_user as a channel moderator, so the ban inputs reach the member lookup.
		ls.Server.must(http.StatusOK, "PATCH", lc.path()+"/members/"+string(viewer), map[string]any{"channel_role": "moderator"})
		for _, in := range inputs {
			real, other := in(string(subject)), in(string(lc.outsider))
			a := v.c.do(real.method, real.path, real.body)
			b := v.c.do(other.method, other.path, other.body)
			if a.Status != b.Status || normalize(a.Body, string(subject)) != normalize(b.Body, string(lc.outsider)) {
				t.Errorf("%s: %s %s answers differently for a hidden member and a non-member:\n%d %s\n%d %s",
					lc.preset, real.method, real.path, a.Status, a.Body, b.Status, b.Body)
			}
		}
		// The upload route takes the uploader as user_id.
		a := v.c.upload(lc.cid+"&user_id="+string(subject), "a.jpg", ls.jpeg)
		b := v.c.upload(lc.cid+"&user_id="+string(lc.outsider), "a.jpg", ls.jpeg)
		if a.Status != b.Status {
			t.Errorf("%s: upload with user_id answers %d and %d", lc.preset, a.Status, b.Status)
		}
	}
	// A distinct channel request on a policy type is refused; the distinct hash is keyed.
	ls.Server.must(http.StatusBadRequest, "POST", "/v1/channels", map[string]any{"type": "review",
		"members": []map[string]any{{"user_id": string(ana), "party": "author"}, {"user_id": string(rae), "party": "reviewer"}}})
	ls.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "members": members("ana", "ben")})
	var stored string
	ls.Must(t, func(ctx context.Context) error {
		return dbRow(ctx, `SELECT distinct_hash FROM channels WHERE type = 'messaging' AND distinct_hash IS NOT NULL LIMIT 1`, nil, &stored)
	})
	set := []string{string(testkit.ID("ana")), string(testkit.ID("ben"))}
	sort.Strings(set)
	plain := sha256.Sum256([]byte(strings.Join(set, "\n")))
	plain2 := sha256.Sum256([]byte(strings.Join(set, ",")))
	if stored == "" || stored == hex.EncodeToString(plain[:]) || stored == hex.EncodeToString(plain2[:]) {
		t.Fatalf("the distinct hash %q is empty or an unkeyed hash of the member set", stored)
	}
}

// belowFullPair returns a viewer and a member that the viewer sees below full.
func (lc *leakChannel) belowFullPair() (ids.UserID, ids.UserID) {
	for _, v := range lc.members {
		for _, s := range lc.members {
			if v.id != s.id && lc.def.Matrix[lc.stage][v.party][s.party] != disclosure.Full {
				return v.id, s.id
			}
		}
	}
	return "", ""
}

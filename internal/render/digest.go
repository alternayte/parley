package render

import (
	"bytes"
	"context"
	"fmt"
	htmltemplate "html/template"
	"strconv"
	texttemplate "text/template"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
)

// Digest limits (§13.3).
const (
	DigestChannels = 10
	DigestMessages = 3
)

// DigestContent is the content of an email digest for one user, rendered through the resolver for that user.
type DigestContent struct {
	Unread   int             `json:"unread"`
	Channels []DigestChannel `json:"channels"`
}

// DigestChannel is one channel with unread messages in a digest.
type DigestChannel struct {
	CID    string       `json:"cid"`
	Name   string       `json:"name"`
	Unread int          `json:"unread"`
	Lines  []DigestLine `json:"lines" doc:"Up to 3 of the newest unread messages; none in content mode hidden"`
}

// DigestLine is one message in a digest.
type DigestLine struct {
	Sender string `json:"sender,omitempty"`
	Text   string `json:"text"`
}

// Digest renders the channels with unread messages of a user, newest first. Policy channels follow the push
// content mode of their channel type (SI-19).
func Digest(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID) (DigestContent, error) {
	out := DigestContent{Channels: []DigestChannel{}}
	type row struct {
		cid      string
		unread   int
		lastRead int64
	}
	var list []row
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT m.cid, m.unread_count, m.last_read_seq FROM channel_members m
		JOIN channels c ON c.app_id = m.app_id AND c.cid = m.cid AND c.deleted_at IS NULL
		WHERE m.app_id = $1 AND m.user_id = $2 AND m.left_at IS NULL AND m.unread_count > 0
		  AND (m.muted_until IS NULL OR m.muted_until <= now())
		ORDER BY c.last_message_at DESC NULLS LAST LIMIT $3`, appID, string(user), DigestChannels)
	if err != nil {
		return out, fmt.Errorf("digest channels: %w", err)
	}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.cid, &r.unread, &r.lastRead); err != nil {
			rows.Close()
			return out, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	v := Viewer{UserID: user}
	for _, r := range list {
		ch, err := channels.Get(ctx, appID, ids.CID(r.cid))
		if err != nil {
			return out, err
		}
		ct, err := channeltypes.Get(ctx, appID, ch.Type)
		if err != nil {
			return out, err
		}
		visible, err := Filter(ctx, keys, appID, ch, v)
		if err != nil {
			return out, err
		}
		items, err := messages.History(ctx, appID, ch, messages.Page{Limit: 50}, visible)
		if err != nil {
			return out, err
		}
		var unread []*messages.Message
		for _, it := range items {
			m := it.Message
			if it.Seq <= r.lastRead || len(unread) == DigestMessages {
				break
			}
			if m == nil || m.DeletedAt != nil || (m.UserID != nil && *m.UserID == string(user)) {
				continue
			}
			unread = append(unread, m)
		}
		if len(unread) == 0 {
			continue // the counted messages are no longer visible
		}
		set, err := Load(ctx, keys, appID, ch, People(unread...))
		if err != nil {
			return out, err
		}
		if err := set.LoadMessages(ctx, unread, user); err != nil {
			return out, err
		}
		dc := DigestChannel{CID: r.cid, Name: ch.Name, Unread: r.unread, Lines: []DigestLine{}}
		mode := ct.Config.PushContentMode
		for i := len(unread) - 1; i >= 0; i-- { // oldest first
			sender, text := contentOf(set.Message(v, unread[i]), mode)
			if mode == "hidden" || mode == "" {
				continue
			}
			dc.Lines = append(dc.Lines, DigestLine{Sender: sender, Text: text})
			if dc.Name == "" {
				dc.Name = sender
			}
		}
		if dc.Name == "" {
			dc.Name = pushChannel
		}
		out.Unread += r.unread
		out.Channels = append(out.Channels, dc)
	}
	return out, nil
}

var digestText = texttemplate.Must(texttemplate.New("text").Parse(`You have {{.Unread}} unread {{if eq .Unread 1}}message{{else}}messages{{end}}.
{{range .Channels}}
{{.Name}} ({{.Unread}} unread)
{{range .Lines}}  {{if .Sender}}{{.Sender}}: {{end}}{{.Text}}
{{end}}{{end}}
Open the app to read and reply.
{{if .Unsubscribe}}
Stop these emails: {{.Unsubscribe}}
{{end}}`))

var digestHTML = htmltemplate.Must(htmltemplate.New("html").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Unread messages</title></head>
<body style="margin:0;padding:24px;background:#f6f6f4;font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;color:#1d1d1b">
<div style="max-width:560px;margin:0 auto;background:#ffffff;border:1px solid #e4e4df;border-radius:8px;padding:24px">
<p style="margin:0 0 16px;font-size:16px">You have <strong>{{.Unread}}</strong> unread {{if eq .Unread 1}}message{{else}}messages{{end}}.</p>
{{range .Channels}}<div style="border-top:1px solid #e4e4df;padding:12px 0">
<p style="margin:0 0 6px;font-weight:600">{{.Name}} <span style="font-weight:400;color:#6b6b66">({{.Unread}} unread)</span></p>
{{range .Lines}}<p style="margin:0 0 4px;font-size:14px">{{if .Sender}}<strong>{{.Sender}}:</strong> {{end}}{{.Text}}</p>
{{end}}</div>
{{end}}<p style="margin:16px 0 0;font-size:14px">Open the app to read and reply.</p>
</div>
{{if .Unsubscribe}}<p style="max-width:560px;margin:12px auto 0;font-size:12px;color:#6b6b66">You get this email because messages waited unread. <a href="{{.Unsubscribe}}" style="color:#6b6b66">Stop these emails</a>.</p>{{end}}
</body></html>
`))

// DigestMessage renders the subject, the plain text and the HTML of a digest. unsubscribe is the address of the
// unsubscribe page; empty leaves the line out (delegate mode).
func DigestMessage(d DigestContent, unsubscribe string) (subject, text, html string, err error) {
	data := struct {
		DigestContent
		Unsubscribe string
	}{d, unsubscribe}
	var tb, hb bytes.Buffer
	if err := digestText.Execute(&tb, data); err != nil {
		return "", "", "", err
	}
	if err := digestHTML.Execute(&hb, data); err != nil {
		return "", "", "", err
	}
	subject = "1 unread message"
	if d.Unread != 1 {
		subject = strconv.Itoa(d.Unread) + " unread messages"
	}
	return subject, tb.String(), hb.String(), nil
}

package channeltypes

import (
	"fmt"
	"slices"
	"strings"
)

// Action is a grantable action (Appendix B.2).
type Action string

// Actions of Appendix B.2.
const (
	ReadChannel       Action = "read_channel"
	SendMessage       Action = "send_message"
	SendSystemMessage Action = "send_system_message"
	UpdateOwnMessage  Action = "update_own_message"
	UpdateAnyMessage  Action = "update_any_message"
	DeleteOwnMessage  Action = "delete_own_message"
	DeleteAnyMessage  Action = "delete_any_message"
	AddReaction       Action = "add_reaction"
	UploadFile        Action = "upload_file"
	AddMembers        Action = "add_members"
	RemoveMembers     Action = "remove_members"
	UpdateChannel     Action = "update_channel"
	FreezeChannel     Action = "freeze_channel"
	TruncateChannel   Action = "truncate_channel"
	DeleteChannel     Action = "delete_channel"
	SetParty          Action = "set_party"
	ChangeStage       Action = "change_stage"
	UpgradePolicy     Action = "upgrade_policy"
	Sign              Action = "sign"
	UseAudience       Action = "use_audience"
	FlagMessage       Action = "flag_message"
	BanUser           Action = "ban_user"
	LegalHold         Action = "legal_hold"
	ExportChannel     Action = "export_channel"
	ReadRevisions     Action = "read_revisions"
)

// AllActions lists every action.
var AllActions = []Action{
	ReadChannel, SendMessage, SendSystemMessage, UpdateOwnMessage, UpdateAnyMessage, DeleteOwnMessage, DeleteAnyMessage,
	AddReaction, UploadFile, AddMembers, RemoveMembers, UpdateChannel, FreezeChannel, TruncateChannel, DeleteChannel,
	SetParty, ChangeStage, UpgradePolicy, Sign, UseAudience, FlagMessage, BanUser, LegalHold, ExportChannel, ReadRevisions,
}

// ServerOnly are the actions that need a server token unless a type grant gives them to a role (SI-09).
var ServerOnly = []Action{SetParty, ChangeStage, UpgradePolicy, LegalHold, ExportChannel, ReadRevisions}

// Grant roles. App roles carry the prefix "app:", channel roles "channel:".
const (
	RoleChannelMember    = "channel:member"
	RoleChannelModerator = "channel:moderator"
	RoleChannelOwner     = "channel:owner"
	RoleAppUser          = "app:user"
	RoleAppModerator     = "app:moderator"
	RoleAppAdmin         = "app:admin"
)

var grantRoles = []string{RoleChannelMember, RoleChannelModerator, RoleChannelOwner, RoleAppUser, RoleAppModerator, RoleAppAdmin}

// Features are the switches of a channel type (Appendix B.3).
type Features struct {
	Reactions     bool `json:"reactions"`
	Threads       bool `json:"threads"`
	Uploads       bool `json:"uploads"`
	Typing        bool `json:"typing"`
	ReadReceipts  bool `json:"read_receipts"`
	Presence      bool `json:"presence"`
	Search        bool `json:"search"`
	URLEnrichment bool `json:"url_enrichment"`
	Mutes         bool `json:"mutes"`
}

// BlocklistRef assigns a blocklist with an action.
type BlocklistRef struct {
	Name   string `json:"name"`
	Action string `json:"action"` // block | flag | mask
}

// Hook configures the before-send hook of a type (§12.2).
type Hook struct {
	URL         string `json:"url"`
	TimeoutMS   int    `json:"timeout_ms"`
	FailureMode string `json:"failure_mode"` // allow | reject
}

// Config is the configuration of a channel type (Appendix B.3).
type Config struct {
	Features            Features            `json:"features"`
	MaxMembers          int                 `json:"max_members"`
	MaxMessageLength    int                 `json:"max_message_length"`
	MaxFileSize         int64               `json:"max_file_size"`
	AllowedMIMETypes    []string            `json:"allowed_mime_types"`
	UnscrubbedTypes     []string            `json:"unscrubbed_types"`
	ScrubImages         bool                `json:"scrub_images"`
	RetentionDays       int                 `json:"retention_days"`
	RecordRetentionDays int                 `json:"record_retention_days"`
	ArchiveAfterDays    int                 `json:"archive_after_days"`
	Grants              map[string][]Action `json:"grants"`
	ClientCanCreate     bool                `json:"client_can_create"`
	DistinctAllowed     bool                `json:"distinct_allowed"`
	PushTemplate        string              `json:"push_template"`
	PushContentMode     string              `json:"push_content_mode"` // full | sender_only | hidden
	BeforeSendHook      *Hook               `json:"before_send_hook,omitempty"`
	Blocklists          []BlocklistRef      `json:"blocklists"`
	SlowModeDefaultS    int                 `json:"slow_mode_default_s"`
}

// Limits of channel type settings.
const (
	DefaultMaxMembers       = 500
	MaxMaxMembers           = 5000
	DefaultMaxMessageLength = 5000
	MaxMaxMessageLength     = 20000
	DefaultMaxFileSize      = 50 << 20
	MaxMaxFileSize          = 500 << 20
)

// DefaultGrants are the grants of Appendix B.2.
func DefaultGrants() map[string][]Action {
	member := []Action{ReadChannel, SendMessage, UpdateOwnMessage, DeleteOwnMessage, AddReaction, UploadFile, FlagMessage, Sign, UseAudience}
	moderator := append(slices.Clone(member), UpdateAnyMessage, DeleteAnyMessage, BanUser, FreezeChannel)
	owner := append(slices.Clone(member), AddMembers, RemoveMembers, UpdateChannel)
	var admin []Action
	for _, a := range AllActions {
		if !slices.Contains(ServerOnly, a) {
			admin = append(admin, a)
		}
	}
	return map[string][]Action{
		RoleChannelMember:    member,
		RoleChannelModerator: moderator,
		RoleChannelOwner:     owner,
		RoleAppUser:          {},
		RoleAppModerator:     slices.Clone(moderator),
		RoleAppAdmin:         admin,
	}
}

// DefaultConfig is the configuration of a new standard channel type.
func DefaultConfig() Config {
	return Config{
		Features: Features{Reactions: true, Threads: true, Uploads: true, Typing: true, ReadReceipts: true,
			Presence: true, Search: true, URLEnrichment: true, Mutes: true},
		MaxMembers:       DefaultMaxMembers,
		MaxMessageLength: DefaultMaxMessageLength,
		MaxFileSize:      DefaultMaxFileSize,
		AllowedMIMETypes: []string{},
		UnscrubbedTypes:  []string{},
		ScrubImages:      true,
		Grants:           DefaultGrants(),
		ClientCanCreate:  true,
		DistinctAllowed:  true,
		PushTemplate:     "{{sender}}: {{text}}",
		PushContentMode:  "full",
		Blocklists:       []BlocklistRef{},
	}
}

// DefaultPolicyConfig is the configuration of a new policy channel type: no distinct channels, no client
// creation, push in hidden mode (SI-19), and the before-send hook fails closed when set.
func DefaultPolicyConfig() Config {
	c := DefaultConfig()
	c.ClientCanCreate = false
	c.DistinctAllowed = false
	c.PushTemplate = "New message in {{channel}}"
	c.PushContentMode = "hidden"
	return c
}

// Validate checks the value rules of a configuration.
func (c Config) Validate() error {
	var problems []string
	if c.MaxMembers < 2 || c.MaxMembers > MaxMaxMembers {
		problems = append(problems, fmt.Sprintf("max_members must be 2 to %d", MaxMaxMembers))
	}
	if c.MaxMessageLength < 1 || c.MaxMessageLength > MaxMaxMessageLength {
		problems = append(problems, fmt.Sprintf("max_message_length must be 1 to %d", MaxMaxMessageLength))
	}
	if c.MaxFileSize < 1 || c.MaxFileSize > MaxMaxFileSize {
		problems = append(problems, fmt.Sprintf("max_file_size must be 1 to %d bytes", MaxMaxFileSize))
	}
	if c.RetentionDays < 0 || c.RecordRetentionDays < 0 || c.ArchiveAfterDays < 0 || c.SlowModeDefaultS < 0 {
		problems = append(problems, "retention, archive and slow mode values cannot be negative")
	}
	if !slices.Contains([]string{"full", "sender_only", "hidden"}, c.PushContentMode) {
		problems = append(problems, "push_content_mode must be full, sender_only or hidden")
	}
	for role, actions := range c.Grants {
		if !slices.Contains(grantRoles, role) {
			problems = append(problems, "grants has an unknown role: "+role)
			continue
		}
		for _, a := range actions {
			if !slices.Contains(AllActions, a) {
				problems = append(problems, fmt.Sprintf("grants for %s has an unknown action: %s", role, a))
			}
		}
	}
	for _, b := range c.Blocklists {
		if !slices.Contains([]string{"block", "flag", "mask"}, b.Action) {
			problems = append(problems, "a blocklist action must be block, flag or mask")
		}
	}
	if h := c.BeforeSendHook; h != nil {
		if !strings.HasPrefix(h.URL, "https://") && !strings.HasPrefix(h.URL, "http://") {
			problems = append(problems, "before_send_hook.url must be an http or https URL")
		}
		if h.TimeoutMS < 1 || h.TimeoutMS > 5000 {
			problems = append(problems, "before_send_hook.timeout_ms must be 1 to 5000")
		}
		if h.FailureMode != "allow" && h.FailureMode != "reject" {
			problems = append(problems, "before_send_hook.failure_mode must be allow or reject")
		}
	}
	if len(problems) > 0 {
		return &InvalidError{Problems: problems}
	}
	return nil
}

// InvalidError lists every problem of a configuration.
type InvalidError struct{ Problems []string }

func (e *InvalidError) Error() string {
	return "invalid channel type: " + strings.Join(e.Problems, "; ")
}

// Allowed reports whether a caller may do an action (§6.3). It is a pure function of grants and roles.
// server is true for a server token. channelRole is empty for a non-member.
func Allowed(c Config, server bool, appRole, channelRole string, action Action) bool {
	if server {
		return true
	}
	if channelRole != "" && slices.Contains(c.Grants["channel:"+channelRole], action) {
		return true
	}
	return appRole != "" && slices.Contains(c.Grants["app:"+appRole], action)
}

package app

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/audit"
)

type auditListIn struct {
	Action string    `query:"action" maxLength:"100" doc:"An action such as user.banned, or a prefix that ends with a dot, such as moderation."`
	Target string    `query:"target" maxLength:"300"`
	Actor  string    `query:"actor" maxLength:"300" doc:"An actor kind (dashboard, server, user, token, system), or kind:id"`
	From   time.Time `query:"from" doc:"Only rows at or after this time"`
	To     time.Time `query:"to" doc:"Only rows before this time"`
	Before int64     `query:"before" minimum:"0" doc:"Cursor: the id of the last row of the previous page"`
	Limit  int       `query:"limit" minimum:"1" maximum:"200" default:"50"`
}

func (in *auditListIn) filter() audit.Filter {
	f := audit.Filter{Action: in.Action, Target: in.Target, Actor: in.Actor, Before: in.Before, Limit: in.Limit}
	if !in.From.IsZero() {
		f.From = &in.From
	}
	if !in.To.IsZero() {
		f.To = &in.To
	}
	return f
}

// AuditPage is a page of the audit log, newest first.
type AuditPage struct {
	Rows []audit.AuditRow `json:"rows"`
	Next int64            `json:"next,omitempty" doc:"The before value of the next page; left out on the last page"`
}

type auditListOut struct{ Body AuditPage }

func auditPage(rows []audit.AuditRow, limit int) *auditListOut {
	out := &auditListOut{Body: AuditPage{Rows: rows}}
	if len(rows) == limit && limit > 0 {
		out.Body.Next = rows[len(rows)-1].ID
	}
	return out
}

func (s *Server) auditRoutes(api huma.API) {
	tags := []string{"Audit"}
	handle(s, api, needAuditor, huma.Operation{OperationID: "listAuditLog", Method: http.MethodGet, Path: "/v1/audit", Tags: tags,
		Summary: "List the audit log of the app",
		Description: "Every change of keys, settings, channel types, policies, stages, signings, upgrades, legal holds, erasures, " +
			"webhooks, providers, moderation and dashboard roles, every view-as and every privileged read writes a row (REQ-CORE-008). " +
			"Callers: a server token, an access token with the audit scope, or a dashboard app_admin or app_auditor. Rows of " +
			"record channels name people only by record subject IDs."},
		func(ctx context.Context, c *Caller, in *auditListIn) (*auditListOut, error) {
			var out *auditListOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				f := in.filter()
				rows, err := audit.List(ctx, f)
				out = auditPage(rows, f.Limit)
				return err
			})
			return out, err
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "listInstanceAuditLog", Method: http.MethodGet, Path: "/v1/admin/audit",
		Tags: tags, Summary: "List the instance rows of the audit log",
		Description: "Rows without an app: instance settings, instance roles, replays and audit purges."},
		func(ctx context.Context, c *Caller, in *auditListIn) (*auditListOut, error) {
			var out *auditListOut
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				f := in.filter()
				rows, err := audit.List(ctx, f)
				out = auditPage(rows, f.Limit)
				return err
			})
			return out, err
		})
}

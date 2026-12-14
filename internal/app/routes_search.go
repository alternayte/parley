package app

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/search"
)

type searchIn struct {
	AsUser
	Query  string    `query:"query" minLength:"2" maxLength:"500" required:"true"`
	CID    string    `query:"cid" maxLength:"130" doc:"Search one channel"`
	UserID string    `query:"user_id" maxLength:"255" doc:"Messages of one user: a user ID, or in a policy channel a handle of that channel"`
	From   time.Time `query:"from"`
	To     time.Time `query:"to"`
	Limit  int       `query:"limit" minimum:"1" maximum:"50" default:"20"`
	Cursor string    `query:"cursor"`
}

// SearchHit is one search result.
type SearchHit struct {
	CID     string         `json:"cid"`
	Message render.Message `json:"message"`
}

type searchOut struct {
	Body struct {
		Results    []SearchHit `json:"results"`
		NextCursor string      `json:"next_cursor,omitempty"`
	}
}

func (s *Server) searchRoutes(api huma.API) {
	handle(s, api, needAppCaller, huma.Operation{OperationID: "searchMessages", Method: http.MethodGet, Path: "/v1/search", Tags: []string{"Search"},
		Summary: "Search the messages that the caller can see"},
		func(ctx context.Context, c *Caller, in *searchIn) (*searchOut, error) {
			out := &searchOut{}
			out.Body.Results = []SearchHit{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				c, err := s.viewAs(ctx, c, in.AsUser, "")
				if err != nil {
					return err
				}
				v := c.Viewer()
				if v.Server {
					return NewProblem("validation_failed", "search renders for one user: set as_user with a server token", "as_user")
				}
				q := search.Query{Viewer: v.UserID, Text: in.Query, CID: ids.CID(in.CID), UserID: in.UserID, Limit: in.Limit, Cursor: in.Cursor}
				if !in.From.IsZero() {
					q.From = &in.From
				}
				if !in.To.IsZero() {
					q.To = &in.To
				}
				res, err := search.Run(ctx, s.Keys, c.App.ID(), q)
				if errors.Is(err, search.ErrInvalid) {
					return NewProblem("validation_failed", err.Error(), "query")
				}
				if err != nil {
					return err
				}
				out.Body.NextCursor = res.NextCursor
				for _, h := range res.Hits {
					set, err := render.Load(ctx, s.Keys, c.App.ID(), h.Channel, render.People(h.Message))
					if err != nil {
						return err
					}
					if err := set.LoadMessages(ctx, []*messages.Message{h.Message}, v.UserID); err != nil {
						return err
					}
					out.Body.Results = append(out.Body.Results, SearchHit{CID: h.Message.CID, Message: set.Message(v, h.Message)})
				}
				return nil
			})
			return out, err
		})
}

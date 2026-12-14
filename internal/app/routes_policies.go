package app

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/disclosure"
)

// PolicyTemplateView is a policy template with one of its versions.
type PolicyTemplateView struct {
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	LatestVersion int                    `json:"latest_version"`
	Version       int                    `json:"version" doc:"The version of definition"`
	VersionID     string                 `json:"version_id"`
	Definition    *disclosure.Definition `json:"definition"`
	CreatedBy     string                 `json:"created_by"`
	CreatedAt     time.Time              `json:"created_at"`
}

func templateView(tv *disclosure.TemplateWithVersion) PolicyTemplateView {
	return PolicyTemplateView{ID: tv.Template.ID().ID.String(), Name: tv.Template.Name, LatestVersion: tv.Template.LatestVersion,
		Version: tv.Version.ID().Version, VersionID: tv.Version.VersionID.String(), Definition: tv.Definition,
		CreatedBy: tv.Version.CreatedBy, CreatedAt: tv.Version.CreatedAt()}
}

// PolicyTemplateSummary is a template in a list.
type PolicyTemplateSummary struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	LatestVersion int       `json:"latest_version"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// PolicyVersionSummary is a version in a list.
type PolicyVersionSummary struct {
	Version   int       `json:"version"`
	VersionID string    `json:"version_id"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// PolicyPreset is a preset of Appendix D.2.
type PolicyPreset struct {
	Name       string                 `json:"name"`
	Definition *disclosure.Definition `json:"definition"`
}

type TemplatePath struct {
	TemplateID string `path:"template_id" format:"uuid"`
}

func (p TemplatePath) id() uuid.UUID { id, _ := uuid.Parse(p.TemplateID); return id }

type createTemplateIn struct {
	Body struct {
		Name       string                 `json:"name" minLength:"1" maxLength:"128"`
		Preset     string                 `json:"preset,omitempty" doc:"Copy a preset. Leave out when definition is given."`
		Definition *disclosure.Definition `json:"definition,omitempty"`
	}
}

type addVersionIn struct {
	TemplatePath
	Body struct {
		Definition disclosure.Definition `json:"definition"`
	}
}

type versionPath struct {
	TemplatePath
	Version int `path:"version" minimum:"1"`
}

type validateIn struct {
	Body struct {
		Definition json.RawMessage `json:"definition"`
	}
}

type validateOut struct {
	Body struct {
		Valid    bool                       `json:"valid"`
		Problems []disclosure.PolicyProblem `json:"problems"`
	}
}

type templateOut struct{ Body PolicyTemplateView }

type templatesOut struct {
	Body struct {
		Templates []PolicyTemplateSummary `json:"templates"`
	}
}

type versionsOut struct {
	Body struct {
		Versions []PolicyVersionSummary `json:"versions"`
	}
}

type presetsOut struct {
	Body struct {
		Presets []PolicyPreset `json:"presets"`
	}
}

func (s *Server) policyRoutes(api huma.API) {
	tags := []string{"Policy templates"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listPolicyPresets", Method: http.MethodGet, Path: "/v1/policy-presets", Tags: tags,
		Summary: "List the policy presets that an app can copy"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*presetsOut, error) {
			out := &presetsOut{}
			for _, n := range disclosure.PresetNames {
				out.Body.Presets = append(out.Body.Presets, PolicyPreset{Name: n, Definition: disclosure.Preset(n)})
			}
			return out, nil
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "validatePolicy", Method: http.MethodPost, Path: "/v1/policy-templates/validate",
		Tags: tags, Summary: "Validate a policy definition and list every problem"},
		func(ctx context.Context, c *Caller, in *validateIn) (*validateOut, error) {
			out := &validateOut{}
			d, err := disclosure.Parse(in.Body.Definition)
			if err != nil {
				out.Body.Problems = []disclosure.PolicyProblem{{Field: "definition", Message: err.Error()}}
				return out, nil
			}
			out.Body.Problems = d.Validate()
			if out.Body.Problems == nil {
				out.Body.Problems = []disclosure.PolicyProblem{}
			}
			out.Body.Valid = len(out.Body.Problems) == 0
			return out, nil
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listPolicyTemplates", Method: http.MethodGet, Path: "/v1/policy-templates", Tags: tags,
		Summary: "List the policy templates of the app"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*templatesOut, error) {
			out := &templatesOut{}
			out.Body.Templates = []PolicyTemplateSummary{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := disclosure.ListTemplates(ctx, c.App.ID())
				for _, t := range list {
					out.Body.Templates = append(out.Body.Templates, PolicyTemplateSummary{ID: t.ID().ID.String(), Name: t.Name,
						LatestVersion: t.LatestVersion, UpdatedAt: t.UpdatedAt()})
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "createPolicyTemplate", Method: http.MethodPost, Path: "/v1/policy-templates", Tags: tags,
		Summary: "Create a policy template from a definition or a preset", DefaultStatus: http.StatusCreated},
		func(ctx context.Context, c *Caller, in *createTemplateIn) (*templateOut, error) {
			d := in.Body.Definition
			if in.Body.Preset != "" {
				if d != nil {
					return nil, NewProblem("validation_failed", "give a preset or a definition, not both", "preset")
				}
				if d = disclosure.Preset(in.Body.Preset); d == nil {
					return nil, NewProblem("validation_failed", "no preset has this name; GET /v1/policy-presets lists them", "preset")
				}
			}
			if d == nil {
				return nil, NewProblem("validation_failed", "give a preset or a definition", "definition")
			}
			var out *templateOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				tv, err := disclosure.CreateTemplate(ctx, c.App.ID(), in.Body.Name, d, c.Actor())
				if err != nil {
					return err
				}
				if err := audit.App(ctx, c.App.ID(), c.Actor(), "policy_template.created", tv.Template.ID().ID.String(),
					map[string]any{"name": tv.Template.Name, "version": 1}); err != nil {
					return err
				}
				out = &templateOut{Body: templateView(tv)}
				return nil
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getPolicyTemplate", Method: http.MethodGet, Path: "/v1/policy-templates/{template_id}",
		Tags: tags, Summary: "Get a policy template with its latest version"},
		func(ctx context.Context, c *Caller, in *TemplatePath) (*templateOut, error) {
			return s.templateVersion(ctx, c, in.id(), 0)
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listPolicyVersions", Method: http.MethodGet,
		Path: "/v1/policy-templates/{template_id}/versions", Tags: tags, Summary: "List the versions of a policy template"},
		func(ctx context.Context, c *Caller, in *TemplatePath) (*versionsOut, error) {
			out := &versionsOut{}
			out.Body.Versions = []PolicyVersionSummary{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := disclosure.ListVersions(ctx, c.App.ID(), in.id())
				for _, v := range list {
					out.Body.Versions = append(out.Body.Versions, PolicyVersionSummary{Version: v.ID().Version, VersionID: v.VersionID.String(),
						CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt()})
				}
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getPolicyVersion", Method: http.MethodGet,
		Path: "/v1/policy-templates/{template_id}/versions/{version}", Tags: tags, Summary: "Get one version of a policy template"},
		func(ctx context.Context, c *Caller, in *versionPath) (*templateOut, error) {
			return s.templateVersion(ctx, c, in.id(), in.Version)
		})
	handle(s, api, needServer, huma.Operation{OperationID: "addPolicyVersion", Method: http.MethodPost,
		Path: "/v1/policy-templates/{template_id}/versions", Tags: tags, DefaultStatus: http.StatusCreated,
		Summary: "Add a version to a policy template. Channels keep their snapshot until a policy upgrade."},
		func(ctx context.Context, c *Caller, in *addVersionIn) (*templateOut, error) {
			var out *templateOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				d := in.Body.Definition
				tv, err := disclosure.AddVersion(ctx, c.App.ID(), in.id(), &d, c.Actor())
				if err != nil {
					return err
				}
				if err := audit.App(ctx, c.App.ID(), c.Actor(), "policy_template.version_added", tv.Template.ID().ID.String(),
					map[string]any{"version": tv.Version.ID().Version}); err != nil {
					return err
				}
				out = &templateOut{Body: templateView(tv)}
				return nil
			})
			return out, err
		})
}

func (s *Server) templateVersion(ctx context.Context, c *Caller, id uuid.UUID, version int) (*templateOut, error) {
	var out *templateOut
	err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
		tv, err := disclosure.GetVersion(ctx, c.App.ID(), id, version)
		if err != nil {
			return err
		}
		out = &templateOut{Body: templateView(tv)}
		return nil
	})
	return out, err
}

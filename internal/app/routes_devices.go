package app

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/alternayte/drel"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/users"
)

// WebPushSubscription is the PushSubscription of a browser (the JSON of PushSubscription.toJSON()).
type WebPushSubscription struct {
	Endpoint string `json:"endpoint" format:"uri" maxLength:"2048"`
	Keys     struct {
		P256dh string `json:"p256dh" minLength:"1" maxLength:"256"`
		Auth   string `json:"auth" minLength:"1" maxLength:"64"`
	} `json:"keys"`
}

// DeviceRegistration registers a push target of the caller (§13.2).
type DeviceRegistration struct {
	Kind         string               `json:"kind" enum:"apns,fcm,webpush"`
	Token        string               `json:"token,omitempty" maxLength:"4096" doc:"The APNs device token or the FCM registration token"`
	Subscription *WebPushSubscription `json:"subscription,omitempty" doc:"Web Push only: the browser's push subscription"`
	ProviderName string               `json:"provider_name,omitempty" maxLength:"64" doc:"The push provider of the app to use, when the app has more than one of this kind"`
}

// DeviceView is a device as the API shows it. The token never leaves Parley again: only its last 4 characters.
type DeviceView struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind" enum:"apns,fcm,webpush"`
	TokenLast4   string    `json:"token_last4"`
	ProviderName string    `json:"provider_name,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// DeviceList holds the devices of the caller.
type DeviceList struct {
	Devices []DeviceView `json:"devices"`
}

type deviceIn struct{ Body DeviceRegistration }

type deviceOut struct{ Body DeviceView }

type deviceListOut struct{ Body DeviceList }

type devicePath struct {
	DeviceID string `path:"device_id" format:"uuid"`
}

func deviceView(d *users.Device) DeviceView {
	return DeviceView{ID: d.ID.String(), Kind: d.Kind, TokenLast4: d.Last4, ProviderName: d.ProviderName, CreatedAt: d.CreatedAt}
}

func (s *Server) pushDeviceRoutes(api huma.API) {
	tags := []string{"Notifications"}
	handle(s, api, needUser, huma.Operation{OperationID: "registerDevice", Method: http.MethodPost, Path: "/v1/devices", Tags: tags,
		DefaultStatus: http.StatusCreated, Summary: "Register a push device of the caller", Description: "A user has at most 25 devices. " +
			"A token that the app already knows moves to the caller."},
		func(ctx context.Context, c *Caller, in *deviceIn) (*deviceOut, error) {
			token := in.Body.Token
			switch {
			case in.Body.Kind == users.DeviceWebPush && in.Body.Subscription == nil:
				return nil, NewProblem("validation_failed", "a webpush device needs subscription", "subscription")
			case in.Body.Kind == users.DeviceWebPush:
				b, err := json.Marshal(in.Body.Subscription)
				if err != nil {
					return nil, err
				}
				token = string(b)
			case token == "":
				return nil, NewProblem("validation_failed", "an apns or fcm device needs token", "token")
			}
			out := &deviceOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				d, err := users.RegisterDevice(ctx, s.Keys, c.App.ID(), c.UserID, in.Body.Kind, token, in.Body.ProviderName)
				if err != nil {
					return err
				}
				out.Body = deviceView(d)
				return nil
			})
			return out, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "listDevices", Method: http.MethodGet, Path: "/v1/devices", Tags: tags,
		Summary: "List the push devices of the caller"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*deviceListOut, error) {
			out := &deviceListOut{Body: DeviceList{Devices: []DeviceView{}}}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := users.Devices(ctx, s.Keys, c.App.ID(), c.UserID)
				for i := range list {
					out.Body.Devices = append(out.Body.Devices, deviceView(&list[i]))
				}
				return err
			}, drel.WithReadOnly())
			return out, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "removeDevice", Method: http.MethodDelete, Path: "/v1/devices/{device_id}",
		Tags: tags, DefaultStatus: http.StatusNoContent, Summary: "Remove a push device of the caller"},
		func(ctx context.Context, c *Caller, in *devicePath) (*struct{}, error) {
			id, _ := uuid.Parse(in.DeviceID)
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return users.RemoveDevice(ctx, c.App.ID(), c.UserID, id)
			})
		})
}

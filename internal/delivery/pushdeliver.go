package delivery

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/users"
)

// push runs one attempt of a push delivery: it renders the content for the recipient now and sends it to each of
// the recipient's devices. A device that the provider calls invalid is removed; a temporary failure is tried again
// on the retry schedule for the devices that failed.
func (d *Deliverer) push(ctx context.Context, rowID uuid.UUID, j PushJob) error {
	user := ids.UserID(j.UserID)
	var content render.PushContent
	var devices []users.Device
	var providers []*Provider
	var secrets map[uuid.UUID]ProviderSecrets
	var count int
	skip := ""
	err := d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
		mode, err := pushMode(ctx, j.AppID)
		if err != nil {
			return err
		}
		if mode != ModeBuiltin {
			skip = "push is " + mode + " for the app"
			return nil
		}
		u, err := users.Get(ctx, j.AppID, user)
		if errors.Is(err, users.ErrNotFound) || (err == nil && u.DeletedAt != nil) {
			skip = "the recipient no longer exists" // §16: a pending row delivers nothing about an erased user
			return nil
		}
		if err != nil {
			return err
		}
		row, err := events.Get(ctx, j.EventLogID)
		if errors.Is(err, events.ErrNotFound) {
			skip = "the event is older than the event log keeps"
			return nil
		}
		if err != nil {
			return err
		}
		if !j.BadgeOnly {
			var ok bool
			if content, ok, err = render.Push(ctx, d.Keys, row, user); err != nil {
				return err
			}
			if !ok {
				skip = "the recipient may no longer see the message"
				return nil
			}
		}
		if count, err = render.Badge(ctx, j.AppID, user); err != nil {
			return err
		}
		if devices, err = users.Devices(ctx, d.Keys, j.AppID, user); err != nil {
			return err
		}
		if len(j.Devices) > 0 {
			devices = slices.DeleteFunc(devices, func(dv users.Device) bool { return !slices.Contains(j.Devices, dv.ID) })
		}
		if providers, err = ListProviders(ctx, j.AppID); err != nil {
			return err
		}
		secrets = map[uuid.UUID]ProviderSecrets{}
		for _, p := range providers {
			if secrets[p.ID], err = p.Secrets(ctx, d.Keys); err != nil {
				return err
			}
		}
		return nil
	}, drel.WithReadOnly())
	if err != nil {
		return err
	}
	if skip != "" || len(devices) == 0 {
		if skip == "" {
			return nil // no device: nothing to do and nothing to log
		}
		return d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
			// The target names no person: the deliveries log keeps no user ID (§16).
			return writeLog(ctx, logRow{outbox: rowID, delivery: j.DeliveryID, target: "push:recipient", event: j.EventLogID,
				status: LogSkipped, err: skip, attempt: j.Attempt})
		})
	}
	msg := PushMessage{Badge: count}
	if !j.BadgeOnly {
		msg.Title, msg.Body, msg.Data = content.Title, content.Body, content.Data
	}
	type outcome struct {
		device users.Device
		res    PushResult
		none   bool
	}
	var outcomes []outcome
	senders := map[uuid.UUID]PushSender{}
	for _, dv := range devices {
		p := providerFor(providers, dv)
		if p == nil {
			outcomes = append(outcomes, outcome{device: dv, none: true})
			continue
		}
		s, ok := senders[p.ID]
		if !ok {
			var err error
			if s, err = newSender(ctx, d.Push, p, secrets[p.ID]); err != nil {
				outcomes = append(outcomes, outcome{device: dv, res: PushResult{Err: err}})
				continue
			}
			senders[p.ID] = s
		}
		cctx, cancel := context.WithTimeout(ctx, pushTimeout)
		r := s.Send(cctx, dv, msg)
		cancel()
		outcomes = append(outcomes, outcome{device: dv, res: r})
	}
	return d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
		var retry []uuid.UUID
		for _, o := range outcomes {
			l := logRow{outbox: rowID, delivery: j.DeliveryID, target: "push:" + o.device.ID.String(), event: j.EventLogID,
				status: LogDelivered, http: o.res.Status, attempt: j.Attempt}
			switch {
			case o.none:
				l.status, l.err = LogSkipped, "the app has no "+o.device.Kind+" provider for this device"
			case o.res.Err == nil:
			case o.res.Invalid:
				l.status, l.err = LogDead, outbound.Describe(o.res.Err)+": the device is removed"
				if err := users.DropDevice(ctx, j.AppID, o.device.ID); err != nil {
					return err
				}
			case o.res.Retry && j.Attempt < len(d.Schedule):
				l.status, l.err = LogFailed, outbound.Describe(o.res.Err)
				retry = append(retry, o.device.ID)
			default:
				l.status, l.err = LogDead, outbound.Describe(o.res.Err)
			}
			if d.Results != nil {
				d.Results("push", l.status)
			}
			if err := writeLog(ctx, l); err != nil {
				return err
			}
		}
		if len(retry) == 0 {
			return nil
		}
		next := j
		next.Attempt++
		next.Devices = retry
		_, err := QueuePush(ctx, next, time.Now().Add(d.Schedule[j.Attempt]))
		return err
	})
}

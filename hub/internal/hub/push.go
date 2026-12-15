package hub

import (
	"context"
	"errors"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
)

// Web Push notifications (docs/hub.md, "Notifications"): opt-in per user and per browser. A push fires when an item enters a
// user's inbox: a pending job approval (only for those who may approve it) and a question or request an agent addressed to them.
// The payload carries no secrets and no job details: only "something needs you" and the inbox link. Details load after sign-in.

// inboxPushPayload is the whole payload a push ever carries.
var inboxPushPayload = []byte(`{"title":"Something needs you","body":"Open the hub to see what is waiting.","url":"/inbox"}`)

// pushTTL is how long a push service may hold a notification for a device that is offline.
const pushTTL = 24 * time.Hour

// VAPID returns the hub's VAPID key pair, generating and keeping one in hub.db on first use.
func (h *Hub) VAPID(ctx context.Context) (*push.VAPID, error) {
	h.pushMu.Lock()
	defer h.pushMu.Unlock()
	if h.vapid != nil {
		return h.vapid, nil
	}
	keys, ok, err := h.store.VAPIDKeys(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		generated, err := push.GenerateVAPID()
		if err != nil {
			return nil, err
		}
		keys, err = h.store.EnsureVAPIDKeys(ctx, generated)
		if err != nil {
			return nil, err
		}
	}
	v, err := push.NewVAPID(keys)
	if err != nil {
		return nil, err
	}
	h.vapid = v
	return v, nil
}

// VAPIDPublicKey is the application server key a browser needs to subscribe.
func (h *Hub) VAPIDPublicKey(ctx context.Context) (string, error) {
	v, err := h.VAPID(ctx)
	if err != nil {
		return "", err
	}
	return v.PublicKey(), nil
}

// notifyUser queues a push to every subscribed browser of one user.
func (h *Hub) notifyUser(userID string) {
	if userID == "" {
		return
	}
	go h.sendPushToUsers([]string{userID})
}

// notifyProjectApprovers queues a push to every enabled admin and owner of a project: those who hold ApproveJob.
func (h *Hub) notifyProjectApprovers(project string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		users, err := h.store.ProjectApprovers(ctx, project)
		if err != nil {
			h.log.Error("push: reading a project's approvers", "project", project, "err", err)
			return
		}
		ids := make([]string, 0, len(users))
		for _, u := range users {
			if !u.Disabled() {
				ids = append(ids, u.ID)
			}
		}
		if len(ids) > 0 {
			h.sendPushToUsers(ids)
		}
	}()
}

// sendPushToUsers sends the inbox notice to every subscription of the given users, dropping subscriptions the push service
// reports gone (404 or 410).
func (h *Hub) sendPushToUsers(userIDs []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	vapid, err := h.VAPID(ctx)
	if err != nil {
		h.log.Error("push: no VAPID keys", "err", err)
		return
	}
	subject := "mailto:hub@localhost"
	for _, userID := range userIDs {
		subs, err := h.store.PushSubscriptionsOfUser(ctx, userID)
		if err != nil {
			h.log.Error("push: reading subscriptions", "user", userID, "err", err)
			continue
		}
		for _, sub := range subs {
			sendCtx, sendCancel := context.WithTimeout(ctx, 8*time.Second)
			status, err := push.Send(sendCtx, h.pushClient, push.Subscription{Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth},
				inboxPushPayload, pushTTL, vapid, subject)
			sendCancel()
			if err != nil {
				if !errors.Is(err, push.ErrBadSubscription) {
					h.log.Warn("push: delivery failed", "user", userID, "err", err)
				} else {
					h.log.Warn("push: unusable stored subscription removed", "user", userID, "err", err)
					_ = h.store.DeletePushSubscriptionByEndpoint(context.WithoutCancel(ctx), sub.Endpoint)
				}
				continue
			}
			if status == 404 || status == 410 {
				if err := h.store.DeletePushSubscriptionByEndpoint(context.WithoutCancel(ctx), sub.Endpoint); err != nil {
					h.log.Error("push: removing a gone subscription", "user", userID, "err", err)
				}
				continue
			}
			if status < 200 || status >= 300 {
				h.log.Warn("push: push service refused", "user", userID, "status", status)
			}
		}
	}
}

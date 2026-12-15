package hub

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
)

// Web Push notifications (docs/hub.md, "Notifications"): opt-in per user and per browser. A push fires when an item enters a
// user's inbox: a pending job approval (only for those who may approve it) and a question or request an agent addressed to them.
// The payload carries no secrets and no job details: only "something needs you" and the inbox link. Details load after sign-in.

// inboxPushPayload is the whole payload a push ever carries.
var inboxPushPayload = []byte(`{"title":"Something needs you","body":"Open the hub to see what is waiting.","url":"/inbox"}`)

const (
	// pushTTL is how long a push service may hold a notification for a device that is offline.
	pushTTL = 24 * time.Hour
	// pushWorkers is the fixed number of goroutines that deliver pushes.
	pushWorkers = 4
	// pushQueueSize is how many users may wait for a push; when it is full a new notification is dropped and logged.
	pushQueueSize = 256
)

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

// notifyUser queues a push to every subscribed browser of one user. A fixed set of workers sends them, and at most one notification
// per user waits at a time: notifications share their tag, so one is enough. A full queue drops and logs instead of piling up.
func (h *Hub) notifyUser(userID string) {
	if userID == "" {
		return
	}
	h.pushOnce.Do(func() {
		for i := 0; i < pushWorkers; i++ {
			go h.pushWorker()
		}
	})
	h.pushQueueMu.Lock()
	if h.pushPending[userID] {
		h.pushQueueMu.Unlock()
		return
	}
	if len(h.pushPending) >= pushQueueSize {
		h.pushQueueMu.Unlock()
		h.log.Warn("push: queue full, dropping notification", "user", userID)
		return
	}
	h.pushPending[userID] = true
	h.pushQueueMu.Unlock()
	select {
	case h.pushQueue <- userID:
	default:
		h.pushQueueMu.Lock()
		delete(h.pushPending, userID)
		h.pushQueueMu.Unlock()
		h.log.Warn("push: queue full, dropping notification", "user", userID)
	}
}

func (h *Hub) pushWorker() {
	for userID := range h.pushQueue {
		h.sendPushToUser(userID)
		h.pushQueueMu.Lock()
		delete(h.pushPending, userID)
		h.pushQueueMu.Unlock()
	}
}

// notifyProjectApprovers queues a push to every enabled admin and owner of a project: those who hold ApproveJob.
func (h *Hub) notifyProjectApprovers(ctx context.Context, project string) {
	users, err := h.store.ProjectApprovers(ctx, project)
	if err != nil {
		h.log.Error("push: reading a project's approvers", "project", project, "err", err)
		return
	}
	for _, u := range users {
		if !u.Disabled() {
			h.notifyUser(u.ID)
		}
	}
}

// sendPushToUser sends the inbox notice to every subscription of one user, dropping subscriptions the push service reports gone
// (401, 403, 404 or 410).
func (h *Hub) sendPushToUser(userID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	vapid, err := h.VAPID(ctx)
	if err != nil {
		h.log.Error("push: no VAPID keys", "err", err)
		return
	}
	subs, err := h.store.PushSubscriptionsOfUser(ctx, userID)
	if err != nil {
		h.log.Error("push: reading subscriptions", "user", userID, "err", err)
		return
	}
	for _, sub := range subs {
		sendCtx, sendCancel := context.WithTimeout(ctx, 8*time.Second)
		status, err := push.Send(sendCtx, h.pushClient, push.Subscription{Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth},
			inboxPushPayload, pushTTL, vapid, h.pushSubject)
		sendCancel()
		host, safeErr := pushFailure(sub.Endpoint, err)
		if err != nil {
			if errors.Is(err, push.ErrBadSubscription) {
				h.log.Warn("push: unusable stored subscription removed", "user", userID, "host", host, "err", safeErr)
				_ = h.store.DeletePushSubscriptionByEndpoint(context.WithoutCancel(ctx), sub.Endpoint)
			} else {
				h.log.Warn("push: delivery failed", "user", userID, "host", host, "err", safeErr)
			}
			continue
		}
		if status == 401 || status == 403 || status == 404 || status == 410 {
			h.log.Warn("push: push service rejected the subscription, removed", "user", userID, "host", host, "status", status)
			if err := h.store.DeletePushSubscriptionByEndpoint(context.WithoutCancel(ctx), sub.Endpoint); err != nil {
				h.log.Error("push: removing a rejected subscription", "user", userID, "host", host, "err", err)
			}
			continue
		}
		if status < 200 || status >= 300 {
			h.log.Warn("push: push service refused", "user", userID, "host", host, "status", status)
		}
	}
}

// pushFailure returns an endpoint's host and an error without the endpoint URL: an endpoint is a per-device capability, and logs
// must not hold it.
func pushFailure(endpoint string, err error) (string, error) {
	host := ""
	if u, parseErr := url.Parse(endpoint); parseErr == nil {
		host = u.Host
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		err = uerr.Err
	}
	return host, err
}

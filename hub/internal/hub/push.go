package hub

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// Web Push notifications (docs/hub.md, "Notifications"): opt-in per user and per browser. A push fires when an item enters a
// user's inbox: a pending job approval (only for those who may approve it) and a question or request an agent addressed to them.
// The payload carries no secrets and no job details: only "something needs you" and the inbox link. Details load after sign-in.

// inboxPushPayload is the whole payload an inbox push ever carries.
var inboxPushPayload = []byte(`{"title":"Something needs you","body":"Open the hub to see what is waiting.","url":"/inbox"}`)

// testPushPayload is what "Send test notification" delivers to one device.
var testPushPayload = []byte(`{"title":"Test notification","body":"Notifications work on this device.","url":"/settings/account"}`)

// PushFailureError is returned when a test notification could not be delivered. Its message carries no endpoint URL.
type PushFailureError struct{ Status int }

func (e PushFailureError) Error() string {
	if e.Status > 0 {
		return fmt.Sprintf("The push service answered %d.", e.Status)
	}
	return "The push service could not be reached."
}

const (
	// pushTTL is how long a push service may hold a notification for a device that is offline.
	pushTTL = 24 * time.Hour
	// pushWorkers is the fixed number of goroutines that deliver pushes.
	pushWorkers = 4
	// pushQueueSize is how many users may wait for a push; when it is full a new notification is dropped and logged.
	pushQueueSize = 256
	// testPushCooldown is the minimum time between two test notifications to the same device.
	testPushCooldown = 10 * time.Second
	// testPushConcurrency bounds how many test notifications may be in flight at once.
	testPushConcurrency = 4
)

// ErrPushThrottled is returned for a second test notification to the same device within testPushCooldown, or while the hub is
// already sending the maximum number of test notifications.
var ErrPushThrottled = errors.New("wait before sending another test notification")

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
	if h.pushWaiting[userID] {
		h.pushQueueMu.Unlock()
		return // one waiting notification is already enough
	}
	if len(h.pushInFlight)+len(h.pushWaiting) >= pushQueueSize {
		h.pushQueueMu.Unlock()
		h.log.Warn("push: queue full, dropping notification", "user", userID)
		return
	}
	if h.pushInFlight[userID] {
		// One notification is in flight: keep one waiting, which the worker starts when the send returns.
		h.pushWaiting[userID] = true
		h.pushQueueMu.Unlock()
		return
	}
	h.pushInFlight[userID] = true
	h.pushQueueMu.Unlock()
	if !h.enqueuePush(userID) {
		h.pushQueueMu.Lock()
		delete(h.pushInFlight, userID)
		h.pushQueueMu.Unlock()
	}
}

func (h *Hub) enqueuePush(userID string) bool {
	select {
	case h.pushQueue <- userID:
		return true
	default:
		h.log.Warn("push: queue full, dropping notification", "user", userID)
		return false
	}
}

func (h *Hub) pushWorker() {
	for userID := range h.pushQueue {
		h.sendPushToUser(userID)
		h.pushQueueMu.Lock()
		delete(h.pushInFlight, userID)
		if h.pushWaiting[userID] {
			delete(h.pushWaiting, userID)
			h.pushInFlight[userID] = true
			if !h.enqueuePush(userID) {
				delete(h.pushInFlight, userID)
			}
		}
		h.pushQueueMu.Unlock()
	}
}

// validVAPIDSubject reports whether subject is a usable VAPID contact claim: a mailto: or an https:// address.
func validVAPIDSubject(subject string) bool {
	u, err := url.Parse(subject)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "mailto":
		return u.Opaque != "" || u.Path != ""
	case "https":
		return u.Host != ""
	}
	return false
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
// (404 or 410).
func (h *Hub) sendPushToUser(userID string) {
	if h.pushSubject == "" {
		return // no valid VAPID subject: disabled at startup, logged there
	}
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
		status, sendErr, host, rawErr := h.deliverPush(ctx, vapid, sub, inboxPushPayload, "egzo-inbox")
		if rawErr != nil {
			if errors.Is(rawErr, push.ErrBadSubscription) {
				h.log.Warn("push: unusable stored subscription removed", "user", userID, "host", host, "err", sendErr)
			} else {
				h.log.Warn("push: delivery failed", "user", userID, "host", host, "err", sendErr)
			}
			continue
		}
		if isGonePushStatus(status) {
			h.log.Warn("push: push service reported the subscription gone, removed", "user", userID, "host", host, "status", status)
			continue
		}
		if status == 401 || status == 403 {
			h.log.Warn("push: push service rejected the VAPID authorization; check the VAPID keys and subject", "user", userID, "host", host, "status", status)
			continue
		}
		if status < 200 || status >= 300 {
			h.log.Warn("push: push service refused", "user", userID, "host", host, "status", status)
		}
	}
}

// PushDevices lists the signed-in user's subscribed devices, oldest first.
func (h *Hub) PushDevices(ctx context.Context, user store.User) ([]store.PushSubscription, error) {
	return h.store.PushSubscriptionsOfUser(ctx, user.ID)
}

// RemovePushDevice deletes one of the signed-in user's subscriptions by id. Another user's id is ErrNotFound.
func (h *Hub) RemovePushDevice(ctx context.Context, user store.User, id string) error {
	if user.Disabled() {
		return ErrForbidden
	}
	removed, err := h.store.DeletePushSubscriptionByID(ctx, user.ID, id)
	if err != nil {
		return err
	}
	if !removed {
		return ErrNotFound
	}
	return nil
}

// SendTestNotification delivers a test notification to one of the signed-in user's devices. It returns ErrNotFound for an unknown
// device or another user's; a PushFailureError when the push service did not accept it. Delivery outcomes are recorded as for
// any other push.
func (h *Hub) SendTestNotification(ctx context.Context, user store.User, id string) error {
	if user.Disabled() {
		return ErrForbidden
	}
	// A client disconnect must not turn a test send into a failure: the whole operation ignores the request's cancellation.
	ctx = context.WithoutCancel(ctx)
	sub, err := h.store.PushSubscriptionOfUserByID(ctx, user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if h.pushSubject == "" {
		return PushFailureError{Status: 0} // no valid VAPID subject: disabled at startup, logged there
	}
	now := time.Now()
	h.testPushMu.Lock()
	if last, ok := h.testPushLast[sub.ID]; ok && now.Sub(last) < testPushCooldown {
		h.testPushMu.Unlock()
		return ErrPushThrottled
	}
	select {
	case h.testPushSlot <- struct{}{}:
	default:
		h.testPushMu.Unlock()
		return ErrPushThrottled
	}
	if len(h.testPushLast) > 1000 {
		for id, at := range h.testPushLast {
			if now.Sub(at) >= testPushCooldown {
				delete(h.testPushLast, id)
			}
		}
	}
	h.testPushLast[sub.ID] = now
	h.testPushMu.Unlock()
	defer func() { <-h.testPushSlot }()
	vapid, err := h.VAPID(ctx)
	if err != nil {
		return err
	}
	status, sendErr, host, rawErr := h.deliverPush(ctx, vapid, sub, testPushPayload, "egzo-test")
	if rawErr != nil {
		if errors.Is(rawErr, push.ErrBadSubscription) {
			h.log.Warn("push: unusable stored subscription removed", "user", user.ID, "host", host)
			return PushFailureError{Status: 0}
		}
		h.log.Warn("push: test delivery failed", "user", user.ID, "host", host, "err", sendErr)
		return PushFailureError{Status: 0}
	}
	if isGonePushStatus(status) {
		h.log.Warn("push: push service reported the subscription gone, removed", "user", user.ID, "host", host, "status", status)
		return PushFailureError{Status: status}
	}
	if status == 401 || status == 403 {
		h.log.Warn("push: push service rejected the VAPID authorization; check the VAPID keys and subject", "user", user.ID, "host", host, "status", status)
		return PushFailureError{Status: status}
	}
	if status < 200 || status >= 300 {
		h.log.Warn("push: push service refused the test notification", "user", user.ID, "host", host, "status", status)
		return PushFailureError{Status: status}
	}
	return nil
}

// deliverPush sends payload to one subscription and updates its delivery history. It removes the subscription when the push
// service reports it gone (404 or 410) or its keys are unusable; 401/403 are recorded as failures (a VAPID problem) and kept. It
// returns the HTTP status, a log-safe error, the endpoint host and the raw send error when the request itself failed.
func (h *Hub) deliverPush(ctx context.Context, vapid *push.VAPID, sub store.PushSubscription, payload []byte, topic string) (status int, safeErr error, host string, rawErr error) {
	sendCtx, sendCancel := context.WithTimeout(ctx, 8*time.Second)
	status, rawErr = push.Send(sendCtx, h.pushClient, push.Subscription{Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth},
		payload, pushTTL, vapid, h.pushSubject, topic)
	sendCancel()
	host, safeErr = pushFailure(sub.Endpoint, rawErr)
	now := time.Now().UTC()
	writeCtx := context.WithoutCancel(ctx)
	switch {
	case rawErr != nil:
		if errors.Is(rawErr, push.ErrBadSubscription) {
			_ = h.store.DeletePushSubscriptionByEndpoint(writeCtx, sub.Endpoint)
		} else {
			_ = h.store.RecordPushDelivery(writeCtx, sub.ID, false, 0, now)
		}
		return 0, safeErr, host, rawErr
	case isGonePushStatus(status):
		_ = h.store.DeletePushSubscriptionByEndpoint(writeCtx, sub.Endpoint)
		return status, fmt.Errorf("the push service answered %d", status), host, nil
	case status >= 200 && status < 300:
		_ = h.store.RecordPushDelivery(writeCtx, sub.ID, true, status, now)
		return status, nil, host, nil
	default:
		_ = h.store.RecordPushDelivery(writeCtx, sub.ID, false, status, now)
		return status, fmt.Errorf("the push service answered %d", status), host, nil
	}
}

func isGonePushStatus(status int) bool {
	return status == 404 || status == 410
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

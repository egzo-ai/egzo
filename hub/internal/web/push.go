package web

import (
	"net/http"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// Notifications (docs/hub.md): opt-in Web Push, one subscription per user and browser. The browser subscribes with the hub's
// VAPID public key and hands the subscription to POST /api/v1/me/push; sign-out and DELETE /api/v1/me/push drop it.

// maxPushSubscriptions is how many browsers one user may subscribe at once.
const maxPushSubscriptions = 20

// pushOptions answers the VAPID public key a browser needs for PushManager.subscribe, and how many subscriptions the user has.
// GET /api/v1/me/push
func (s *Server) pushOptions(w http.ResponseWriter, r *http.Request, user store.User) {
	key, err := s.hub.VAPIDPublicKey(r.Context())
	if err != nil {
		s.problem(w, r, err)
		return
	}
	subs, err := s.hub.Store().PushSubscriptionsOfUser(r.Context(), user.ID)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"publicKey": key, "subscriptions": len(subs)})
}

// pushStatus says whether a browser endpoint belongs to the signed-in user: me, other (another user's on this browser), or none
// (unknown to the hub). The endpoint is in the POST body so the capability URL stays out of access logs.
// POST /api/v1/me/push/status
func (s *Server) pushStatus(w http.ResponseWriter, r *http.Request, user store.User) {
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if !decode(w, r, &in) {
		return
	}
	owner, ok, err := s.hub.Store().PushEndpointUser(r.Context(), in.Endpoint)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	ownership := "none"
	if ok {
		if owner == user.ID {
			ownership = "me"
		} else {
			ownership = "other"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ownership": ownership})
}

type pushSubscriptionJSON struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// subscribePush stores the browser's subscription for the signed-in user. POST /api/v1/me/push
func (s *Server) subscribePush(w http.ResponseWriter, r *http.Request, user store.User) {
	var in pushSubscriptionJSON
	if !decode(w, r, &in) {
		return
	}
	if err := push.ValidateSubscription(in.Endpoint, in.Keys.P256dh, in.Keys.Auth); err != nil {
		s.apiFail(w, http.StatusBadRequest, "bad_request", "That is not a usable push subscription.")
		return
	}
	subs, err := s.hub.Store().PushSubscriptionsOfUser(r.Context(), user.ID)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	if len(subs) >= maxPushSubscriptions {
		existing := false
		for _, sub := range subs {
			if sub.Endpoint == in.Endpoint {
				existing = true
				break
			}
		}
		if !existing {
			s.apiFail(w, http.StatusBadRequest, "bad_request", "Too many notification subscriptions. Turn one off on another browser first.")
			return
		}
	}
	ua := r.UserAgent()
	if len(ua) > 512 {
		ua = ua[:512]
	}
	if err := s.hub.Store().SavePushSubscription(r.Context(), store.PushSubscription{
		Endpoint: in.Endpoint, UserID: user.ID, P256dh: in.Keys.P256dh, Auth: in.Keys.Auth, UserAgent: ua,
	}); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type pushDeviceJSON struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	SubscribedAt      time.Time  `json:"subscribedAt"`
	LastSuccessAt     *time.Time `json:"lastSuccessAt,omitempty"`
	LastFailureAt     *time.Time `json:"lastFailureAt,omitempty"`
	LastFailureStatus int        `json:"lastFailureStatus"`
	ThisBrowser       bool       `json:"thisBrowser"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// pushDevices lists the signed-in user's devices. GET /api/v1/me/push/devices
func (s *Server) pushDevices(w http.ResponseWriter, r *http.Request, user store.User) {
	s.writePushDevices(w, r, user, "")
}

// pushDevicesMarked lists the user's devices with thisBrowser on the endpoint in the POST body, so the capability URL stays out
// of access logs. POST /api/v1/me/push/devices
func (s *Server) pushDevicesMarked(w http.ResponseWriter, r *http.Request, user store.User) {
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.writePushDevices(w, r, user, in.Endpoint)
}

func (s *Server) writePushDevices(w http.ResponseWriter, r *http.Request, user store.User, endpoint string) {
	subs, err := s.hub.PushDevices(r.Context(), user)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	out := make([]pushDeviceJSON, 0, len(subs))
	for _, sub := range subs {
		out = append(out, pushDeviceJSON{
			ID: sub.ID, Name: pushDeviceName(sub.UserAgent), SubscribedAt: sub.CreatedAt,
			LastSuccessAt: timePtr(sub.LastSuccessAt), LastFailureAt: timePtr(sub.LastFailureAt),
			LastFailureStatus: sub.LastFailureStatus, ThisBrowser: endpoint != "" && sub.Endpoint == endpoint,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

// deletePushDevice removes one of the signed-in user's devices by id. DELETE /api/v1/me/push/devices/{id}
func (s *Server) deletePushDevice(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.RemovePushDevice(r.Context(), user, r.PathValue("id")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// testPushDevice sends a test notification to one of the signed-in user's devices. POST /api/v1/me/push/devices/{id}/test
func (s *Server) testPushDevice(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.hub.SendTestNotification(r.Context(), user, r.PathValue("id")); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// unsubscribePush removes one browser's subscription (or all of the user's when no endpoint is given). DELETE /api/v1/me/push
func (s *Server) unsubscribePush(w http.ResponseWriter, r *http.Request, user store.User) {
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.hub.Store().DeletePushSubscription(r.Context(), user.ID, in.Endpoint); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

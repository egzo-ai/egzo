package web

import (
	"net/http"

	"github.com/egzo-ai/egzo/hub/internal/push"
	"github.com/egzo-ai/egzo/hub/internal/store"
)

// Notifications (docs/hub.md): opt-in Web Push, one subscription per user and browser. The browser subscribes with the hub's
// VAPID public key and hands the subscription to POST /api/v1/me/push; sign-out and DELETE /api/v1/me/push drop it.

// maxPushSubscriptions is how many browsers one user may subscribe at once.
const maxPushSubscriptions = 20

// pushOptions answers the VAPID public key a browser needs for PushManager.subscribe, how many subscriptions the user has, and,
// when ?endpoint= names this browser's subscription, whether this user opted that browser in.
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
	enabled := false
	if endpoint := r.URL.Query().Get("endpoint"); endpoint != "" {
		for _, sub := range subs {
			if sub.Endpoint == endpoint {
				enabled = true
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"publicKey": key, "subscriptions": len(subs), "enabled": enabled})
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
	if err := s.hub.Store().SavePushSubscription(r.Context(), store.PushSubscription{
		Endpoint: in.Endpoint, UserID: user.ID, P256dh: in.Keys.P256dh, Auth: in.Keys.Auth,
	}); err != nil {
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

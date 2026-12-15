package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// fakePush is the push service of the browser tests: fake subscriptions with known keys, served over TLS at a loopback address, so
// the test can decrypt what the hub sends and check the payload carries no job details.
type fakePush struct {
	server *httptest.Server

	mu     sync.Mutex
	subs   map[string]*fakePushSub
	pushes []fakePushRecord
}

type fakePushSub struct {
	name     string
	endpoint string
	private  *ecdh.PrivateKey
	auth     []byte
	p256dh   string
	authB64  string
}

type fakePushRecord struct {
	Path            string `json:"path"`
	ContentEncoding string `json:"contentEncoding"`
	Authorization   string `json:"authorization"`
	TTL             string `json:"ttl"`
	Topic           string `json:"topic"`
	Payload         string `json:"payload,omitempty"`
	DecryptError    string `json:"decryptError,omitempty"`
}

func newFakePush() (*fakePush, error) {
	f := &fakePush{subs: map[string]*fakePushSub{}}
	f.server = httptest.NewTLSServer(f.handler())
	return f, nil
}

// subscriptionJSON makes (or returns) a fake browser subscription named name: its endpoint and keys, for the PushManager stub.
func (f *fakePush) subscriptionJSON(name string) (map[string]any, error) {
	if name == "" {
		name = "e2e"
	}
	f.mu.Lock()
	sub := f.subs[name]
	f.mu.Unlock()
	if sub == nil {
		key, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		auth := make([]byte, 16)
		if _, err := rand.Read(auth); err != nil {
			return nil, err
		}
		sub = &fakePushSub{
			name: name, endpoint: f.server.URL + "/push/" + name, private: key, auth: auth,
			p256dh:  base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
			authB64: base64.RawURLEncoding.EncodeToString(auth),
		}
		f.mu.Lock()
		f.subs[name] = sub
		f.mu.Unlock()
	}
	return map[string]any{
		"endpoint":       sub.endpoint,
		"expirationTime": nil,
		"keys":           map[string]string{"p256dh": sub.p256dh, "auth": sub.authB64},
	}, nil
}

func (f *fakePush) records() []fakePushRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakePushRecord, len(f.pushes))
	copy(out, f.pushes)
	return out
}

func (f *fakePush) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/push/")
		f.mu.Lock()
		sub := f.subs[name]
		f.mu.Unlock()
		if sub == nil {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		rec := fakePushRecord{
			Path: r.URL.Path, ContentEncoding: r.Header.Get("Content-Encoding"),
			Authorization: r.Header.Get("Authorization"), TTL: r.Header.Get("TTL"), Topic: r.Header.Get("Topic"),
		}
		payload, err := sub.decrypt(body)
		if err != nil {
			rec.DecryptError = err.Error()
		} else {
			rec.Payload = string(payload)
		}
		f.mu.Lock()
		f.pushes = append(f.pushes, rec)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	})
}

// decrypt opens an aes128gcm body (RFC 8188/8291) with the subscription's private key and auth secret.
func (s *fakePushSub) decrypt(body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errBadPush
	}
	salt := body[:16]
	idLen := int(body[20])
	if len(body) < 21+idLen+16 {
		return nil, errBadPush
	}
	asPublicBytes := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]
	asPublic, err := ecdh.P256().NewPublicKey(asPublicBytes)
	if err != nil {
		return nil, err
	}
	shared, err := s.private.ECDH(asPublic)
	if err != nil {
		return nil, err
	}
	prkKey, err := hkdf.Extract(sha256.New, shared, s.auth)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(s.private.PublicKey().Bytes())+string(asPublicBytes), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, err
	}
	for len(plain) > 0 && plain[len(plain)-1] == 0 {
		plain = plain[:len(plain)-1]
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		return nil, errBadPush
	}
	return plain[:len(plain)-1], nil
}

var errBadPush = errors.New("the push body is not an aes128gcm record")

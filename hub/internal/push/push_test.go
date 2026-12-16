package push

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "\n", "")
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		t.Fatalf("base64url %q: %v", s, err)
	}
	return data
}

func TestEncryptMatchesTheRFC8291Example(t *testing.T) {
	plaintext := []byte("When I grow up, I want to be a watermelon")
	uaPublicBytes := b64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	auth := b64(t, "BTBZMqHH6r4Tts7J_aSIgg")
	salt := b64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	senderPrivBytes := b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")
	want := b64(t, "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")

	uaPublic, err := ecdh.P256().NewPublicKey(uaPublicBytes)
	if err != nil {
		t.Fatal(err)
	}
	senderPriv, err := ecdh.P256().NewPrivateKey(senderPrivBytes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := encryptWith(plaintext, uaPublicBytes, auth, uaPublic, senderPriv, salt)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("aes128gcm body = %s\nwant %s", base64.RawURLEncoding.EncodeToString(got), base64.RawURLEncoding.EncodeToString(want))
	}
}

func TestEncryptRoundTripsAndValidatesTheSubscription(t *testing.T) {
	uaKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	endpoint := "https://push.example.net/sub/1"
	p256dh := base64.RawURLEncoding.EncodeToString(uaKey.PublicKey().Bytes())
	authB64 := base64.RawURLEncoding.EncodeToString(auth)
	if err := ValidateSubscription(endpoint, p256dh, authB64); err != nil {
		t.Fatalf("valid subscription: %v", err)
	}
	for _, bad := range []struct{ endpoint, p256dh, auth string }{
		{"http://push.example.net/x", p256dh, authB64},
		{"http://127.0.0.1:9000/push/1", p256dh, authB64},
		{"http://localhost:9000/push/1", p256dh, authB64},
		{"https://127.1/x", p256dh, authB64},
		{"https://2130706433/x", p256dh, authB64},
		{"https://0x7f.0.0.1/x", p256dh, authB64},
		{"https://0x7f000001/x", p256dh, authB64},
		{"https://0177.0.0.1/x", p256dh, authB64},
		{"https://push.example.net/x", "AAAA", authB64},
		{"https://push.example.net/x", p256dh, "AAAA"},
		{"", p256dh, authB64},
	} {
		if err := ValidateSubscription(bad.endpoint, bad.p256dh, bad.auth); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	body, err := Encrypt([]byte(`{"url":"/inbox"}`), p256dh, authB64)
	if err != nil {
		t.Fatal(err)
	}
	// Header is 86 bytes: salt (16), rs (4, 4096), idlen (1, 65), key (65).
	if len(body) <= 86 || body[16] != 0x00 || body[17] != 0x00 || body[18] != 0x10 || body[19] != 0x00 || body[20] != 65 || body[21] != 0x04 {
		t.Errorf("header = %x", body[:min(len(body), 30)])
	}
	if _, err := Encrypt(make([]byte, MaxPayload+1), p256dh, authB64); err != ErrPayloadTooLarge {
		t.Errorf("too large = %v", err)
	}
}

func TestValidateHostRefusesAmbiguousAddresses(t *testing.T) {
	for _, host := range []string{"127.1", "2130706433", "0x7f.0.0.1", "0x7f000001", "0177.0.0.1", "foo.123", "foo.0xabc"} {
		if err := ValidateHost(host); err == nil {
			t.Errorf("ValidateHost(%q) accepted an ambiguous address", host)
		}
	}
	for _, host := range []string{"push.example.net", "localhost", "127.0.0.1", "::1", "my-1.example.net"} {
		if err := ValidateHost(host); err != nil {
			t.Errorf("ValidateHost(%q) = %v", host, err)
		}
	}
}

func TestVAPIDAuthorizationIsAnES256JWTForTheEndpoint(t *testing.T) {
	keys, err := GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	vapid, err := NewVAPID(keys)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "https://push.example.net/push/abc"
	now := time.Unix(1700000000, 0)
	if _, err := vapid.Authorization(endpoint, "", now); err == nil {
		t.Error("an empty VAPID subject was accepted")
	}
	header, err := vapid.Authorization(endpoint, "mailto:hub@example.org", now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(header, "vapid t=") || !strings.Contains(header, ", k="+keys.Public) {
		t.Fatalf("Authorization = %q", header)
	}
	token := strings.TrimPrefix(strings.Split(header, ", k=")[0], "vapid t=")
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		t.Fatalf("JWT = %q", token)
	}
	var head map[string]any
	headJSON := b64(t, parts[0])
	if err := json.Unmarshal(headJSON, &head); err != nil || head["alg"] != "ES256" || head["typ"] != "JWT" {
		t.Errorf("JWT header = %s %v", headJSON, head)
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(b64(t, parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Aud != "https://push.example.net" || claims.Sub != "mailto:hub@example.org" || claims.Exp != now.Add(12*time.Hour).Unix() {
		t.Errorf("claims = %+v", claims)
	}
	sig := b64(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature has %d bytes", len(sig))
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), b64(t, keys.Public))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("the VAPID JWT signature does not verify")
	}
	// A tampered key pair is refused.
	bad := keys
	bad.Public = keys.Private
	if _, err := NewVAPID(bad); err == nil {
		t.Error("a mismatched VAPID key pair loaded")
	}
}

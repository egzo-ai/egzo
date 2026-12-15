// Package push implements Web Push (RFC 8030) with VAPID (RFC 8292) and the aes128gcm content encoding (RFC 8291) using the
// standard library. The hub keeps VAPID keys and sends a payload that is deliberately only a notice and a link.
package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// RecordSize is the aes128gcm record size the hub sends: one record, under the 4096-byte minimum every push service supports.
	RecordSize = 4096
	// MaxPayload is the largest plaintext that fits in one 4096-byte record.
	MaxPayload     = RecordSize - 86 - 16 - 1 // header + GCM tag + delimiter
	MaxEndpointLen = 2048
)

var (
	// ErrBadSubscription is returned for a push subscription whose endpoint or keys are not usable.
	ErrBadSubscription = errors.New("invalid push subscription")
	// ErrPayloadTooLarge is returned when a payload does not fit in one push record.
	ErrPayloadTooLarge = errors.New("push payload too large")
)

// Keys are the hub's VAPID key pair, base64url encoded without padding: the private scalar and the uncompressed public point.
type Keys struct {
	Private string
	Public  string
}

// GenerateVAPID makes a new P-256 VAPID key pair.
func GenerateVAPID() (Keys, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Keys{}, err
	}
	priv, err := key.Bytes()
	if err != nil {
		return Keys{}, err
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return Keys{}, err
	}
	return Keys{
		Private: base64.RawURLEncoding.EncodeToString(priv),
		Public:  base64.RawURLEncoding.EncodeToString(pub),
	}, nil
}

// VAPID signs the authorization JWT for a push endpoint.
type VAPID struct {
	key    *ecdsa.PrivateKey
	public string
}

// NewVAPID parses a stored key pair and checks that its halves match.
func NewVAPID(keys Keys) (*VAPID, error) {
	priv, err := base64.RawURLEncoding.DecodeString(keys.Private)
	if err != nil || len(priv) != 32 {
		return nil, fmt.Errorf("%w: the VAPID private key is not a P-256 scalar", ErrBadSubscription)
	}
	pub, err := base64.RawURLEncoding.DecodeString(keys.Public)
	if err != nil || len(pub) != 65 || pub[0] != 0x04 {
		return nil, fmt.Errorf("%w: the VAPID public key is not an uncompressed P-256 point", ErrBadSubscription)
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), priv)
	if err != nil {
		return nil, fmt.Errorf("%w: the VAPID private key is not a P-256 scalar: %v", ErrBadSubscription, err)
	}
	derived, err := key.PublicKey.Bytes()
	if err != nil || !bytes.Equal(derived, pub) {
		return nil, fmt.Errorf("%w: the VAPID key pair does not match", ErrBadSubscription)
	}
	if _, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub); err != nil {
		return nil, fmt.Errorf("%w: the VAPID public key is not on P-256: %v", ErrBadSubscription, err)
	}
	return &VAPID{key: key, public: keys.Public}, nil
}

// PublicKey is the application server key a browser needs for PushManager.subscribe.
func (v *VAPID) PublicKey() string { return v.public }

// Authorization builds the Authorization header value: `vapid t=<ES256 JWT>, k=<public key>`.
func (v *VAPID) Authorization(endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return "", ErrBadSubscription
	}
	if subject == "" {
		return "", errors.New("a VAPID subject (a mailto: or https URL) is required")
	}
	aud := u.Scheme + "://" + u.Host
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{Aud: aud, Exp: now.Add(12 * time.Hour).Unix(), Sub: subject})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(header + "." + payload))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, digest[:])
	if err != nil {
		return "", err
	}
	// ES256 wants raw R || S, each 32 bytes. Canonicalise S to the lower half: some push services require low-S.
	half := new(big.Int).Rsh(elliptic.P256().Params().N, 1)
	if s.Cmp(half) > 0 {
		s.Sub(elliptic.P256().Params().N, s)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	jwt := header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(sig)
	return "vapid t=" + jwt + ", k=" + v.public, nil
}

// ValidateSubscription checks the endpoint and keys a browser hands the hub before storing them.
func ValidateSubscription(endpoint, p256dh, auth string) error {
	if endpoint == "" || len(endpoint) > MaxEndpointLen {
		return ErrBadSubscription
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" {
		return fmt.Errorf("%w: a push endpoint must be https", ErrBadSubscription)
	}
	if err := ValidateHost(u.Hostname()); err != nil {
		return err
	}
	point, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(p256dh, "="))
	if err != nil || len(point) != 65 || point[0] != 0x04 {
		return fmt.Errorf("%w: p256dh is not an uncompressed P-256 point", ErrBadSubscription)
	}
	if _, err := ecdh.P256().NewPublicKey(point); err != nil {
		return fmt.Errorf("%w: p256dh is not a valid P-256 point", ErrBadSubscription)
	}
	secret, err := decodeKey(auth)
	if err != nil || len(secret) != 16 {
		return fmt.Errorf("%w: auth is not 16 bytes", ErrBadSubscription)
	}
	return nil
}

// ValidateHost refuses ambiguous host names that a proxy or resolver may read as a non-canonical IPv4 address (127.1,
// 2130706433, 0x7f.0.0.1): the last label of a name must not be all digits or a hex number; a valid IP literal is allowed and
// its address is checked when connecting.
func ValidateHost(host string) error {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" {
		return fmt.Errorf("%w: empty host", ErrBadSubscription)
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return nil
	}
	labels := strings.Split(h, ".")
	for _, label := range labels {
		if label == "" {
			return fmt.Errorf("%w: host %q has an empty label", ErrBadSubscription, host)
		}
	}
	last := labels[len(labels)-1]
	allDigits := true
	for _, r := range last {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return fmt.Errorf("%w: host %q is an ambiguous numeric address", ErrBadSubscription, host)
	}
	if strings.HasPrefix(last, "0x") && len(last) > 2 {
		hex := true
		for _, r := range last[2:] {
			if !strings.ContainsRune("0123456789abcdef", r) {
				hex = false
				break
			}
		}
		if hex {
			return fmt.Errorf("%w: host %q is an ambiguous hex address", ErrBadSubscription, host)
		}
	}
	return nil
}

func decodeKey(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// Encrypt seals payload for a subscription's p256dh and auth keys in the aes128gcm content encoding.
func Encrypt(payload []byte, p256dh, auth string) ([]byte, error) {
	if len(payload) == 0 {
		return nil, errors.New("push payload is empty")
	}
	if len(payload) > MaxPayload {
		return nil, ErrPayloadTooLarge
	}
	point, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(p256dh, "="))
	if err != nil || len(point) != 65 {
		return nil, ErrBadSubscription
	}
	uaPublic, err := ecdh.P256().NewPublicKey(point)
	if err != nil {
		return nil, ErrBadSubscription
	}
	authSecret, err := decodeKey(auth)
	if err != nil || len(authSecret) != 16 {
		return nil, ErrBadSubscription
	}
	eph, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encryptWith(payload, point, authSecret, uaPublic, eph, salt)
}

// encryptWith is Encrypt with the ephemeral key and salt given, so a test can check the RFC 8291 example.
func encryptWith(payload, point, authSecret []byte, uaPublic *ecdh.PublicKey, eph *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	asPublic := eph.PublicKey().Bytes()
	shared, err := eph.ECDH(uaPublic)
	if err != nil {
		return nil, err
	}

	// RFC 8291: derive IKM from the ECDH secret and the subscription's auth secret, then CEK and NONCE from the salt.
	prkKey, err := hkdf.Extract(sha256.New, shared, authSecret)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(point)+string(asPublic), 32)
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

	header := make([]byte, 0, 16+4+1+len(asPublic))
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, RecordSize)
	header = append(header, byte(len(asPublic)))
	header = append(header, asPublic...)

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plaintext := make([]byte, 0, len(payload)+1)
	plaintext = append(plaintext, payload...)
	plaintext = append(plaintext, 0x02) // last record, no padding
	// RFC 8188 authenticates the record with no additional data: the header is in the body and feeds the key and nonce derivation.
	ciphertext := gcm.Seal(nil, nonce, plaintext, nil)
	out := make([]byte, 0, len(header)+len(ciphertext))
	out = append(out, header...)
	out = append(out, ciphertext...)
	return out, nil
}

// Subscription is one browser's push subscription.
type Subscription struct {
	Endpoint string
	P256dh   string
	Auth     string
}

// Send posts one encrypted Web Push message. It returns the push service's HTTP status; the caller decides what a 404 or 410 means.
func Send(ctx context.Context, client *http.Client, sub Subscription, payload []byte, ttl time.Duration, vapid *VAPID, subject string) (int, error) {
	if err := ValidateSubscription(sub.Endpoint, sub.P256dh, sub.Auth); err != nil {
		return 0, err
	}
	body, err := Encrypt(payload, sub.P256dh, sub.Auth)
	if err != nil {
		return 0, err
	}
	authz, err := vapid.Authorization(sub.Endpoint, subject, time.Now())
	if err != nil {
		return 0, err
	}
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", strconv.Itoa(max(0, int(ttl.Seconds()))))
	req.Header.Set("Urgency", "normal")
	// One topic holds only the latest pending notification for an offline device; tag "egzo-inbox" makes them one.
	req.Header.Set("Topic", "egzo-inbox")
	req.Header.Set("Authorization", authz)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

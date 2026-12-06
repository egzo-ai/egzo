// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// maxScannedBody bounds a request body the proxy buffers to swap placeholders in it.
const maxScannedBody = 1 << 20

// swapper replaces an agent's stand-ins (its placeholders) with secret values in its requests to one host, only where the
// service of each says the value may go: a field of a form or JSON body, or a header, where the password of a Basic
// credential counts as the header's value. A request without the stand-in goes as it was sent: it gets no credential. Anywhere else (the path, the query, another field, which a
// site may echo back) a placeholder stays a meaningless string. The value is encoded for the place it lands in, so a
// secret with a quote, an ampersand or a space cannot break out of a form field or a JSON string.
type swapper struct {
	subs []Substitution
}

func newSwapper(subs []Substitution) *swapper {
	subs = slices.DeleteFunc(slices.Clone(subs), func(sub Substitution) bool { return sub.Placeholder == "" }) // "" is in every text
	if len(subs) == 0 {
		return nil
	}
	return &swapper{subs: subs}
}

// jsonEscape is the content of a JSON string for text, without the quotes and without escaping <, > and &.
func jsonEscape(text string) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(text) // the client went away: the next write says so
	encoded := strings.TrimSuffix(out.String(), "\n")
	return encoded[1 : len(encoded)-1]
}

// isUpgrade tells a protocol upgrade (WebSocket), which carries no body to scan, the way
// net/http/httputil.ReverseProxy does: the Connection header has the "upgrade" token.
func isUpgrade(r *http.Request) bool {
	if r.Header.Get("Upgrade") == "" {
		return false
	}
	for _, value := range r.Header.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// swap is one request being swapped: which placeholders were swapped, and which were seen anywhere.
type swap struct {
	s              *swapper
	swapped, found []bool
}

// replace swaps in text the placeholders of the services that allow the place (allowed), with each secret encoded by
// encode, in a single pass: a secret that contains another placeholder is not swapped again.
func (w *swap) replace(text string, allowed func(Substitution) bool, encode func(string) string) string {
	var pairs []string
	for i, sub := range w.s.subs {
		if strings.Contains(text, sub.Placeholder) && allowed(sub) {
			w.swapped[i] = true
			pairs = append(pairs, sub.Placeholder, encode(sub.Secret))
		}
	}
	if pairs == nil {
		return text
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// whole swaps a field's value that is exactly the placeholder of a service that allows the field, with its secret encoded by
// encode. A value with anything around the placeholder stays as it is: a server may split it into fields of its own (a
// ";" in a form, a form inside a JSON string), and one of those may be echoed back.
func (w *swap) whole(value string, allowed func(Substitution) bool, encode func(string) string) (string, bool) {
	for i, sub := range w.s.subs {
		if value == sub.Placeholder && allowed(sub) {
			w.swapped[i] = true
			return encode(sub.Secret), true
		}
	}
	return "", false
}

// strictForm reports whether a form body has only the bytes a browser leaves unencoded in one: a body with anything else
// may read as something other than a form to the server (JSON, or a form split on ";"), and gets nothing swapped.
func strictForm(data []byte) bool {
	for _, b := range data {
		switch {
		case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		case strings.IndexByte("-._~*%+=&", b) >= 0:
		default:
			return false
		}
	}
	return true
}

// note marks the placeholders text mentions.
func (w *swap) note(text string) {
	for i, sub := range w.s.subs {
		w.found[i] = w.found[i] || strings.Contains(text, sub.Placeholder)
	}
}

func raw(secret string) string { return secret }

// header swaps the placeholders in the value of a header: inside the value, as `Bearer <placeholder>` or a raw key, or as the
// whole password of a Basic credential, which is decoded and encoded again around the secret (git sends its token that way).
func (w *swap) header(name, value string) string {
	if scheme, encoded, ok := strings.Cut(value, " "); ok && strings.EqualFold(scheme, "Basic") {
		if decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded)); err == nil {
			if user, password, ok := strings.Cut(string(decoded), ":"); ok {
				w.note(password)
				if secret, ok := w.whole(password, headerAllowed(name), raw); ok {
					return scheme + " " + base64.StdEncoding.EncodeToString([]byte(user+":"+secret))
				}
			}
		}
	}
	w.note(value)
	return w.replace(value, headerAllowed(name), raw)
}

func headerAllowed(name string) func(Substitution) bool {
	return func(sub Substitution) bool {
		return slices.ContainsFunc(sub.Headers, func(header string) bool { return strings.EqualFold(header, name) })
	}
}

func fieldAllowed(name string) func(Substitution) bool {
	return func(sub Substitution) bool { return slices.Contains(sub.Fields, name) }
}

// apply swaps the placeholders in r, in place, and returns the services whose placeholder it swapped, and those whose
// placeholder it saw but did not swap, being outside their fields and headers. When the request must be refused it
// returns the status and a reason that is safe to log and to show: never a value, a body or a query string.
func (s *swapper) apply(r *http.Request) (swapped, outside []string, status int, reason string) {
	w := &swap{s: s, swapped: make([]bool, len(s.subs)), found: make([]bool, len(s.subs))}
	defer func() {
		if status != 0 {
			swapped, outside = nil, nil
			return
		}
		for i, sub := range s.subs {
			switch {
			case w.swapped[i] && !slices.Contains(swapped, sub.Service):
				swapped = append(swapped, sub.Service)
			case w.found[i] && !w.swapped[i] && !slices.Contains(outside, sub.Service):
				outside = append(outside, sub.Service)
			}
		}
	}()
	// Every refusal is decided on the original request, before anything is swapped, and its reason is a fixed
	// sentence: nothing in it comes from the request, so a refusal can never carry a secret back to the agent.
	var data []byte
	// Only a service with fields swaps in a body: a host whose stand-ins all go in headers gets its bodies as they are, of any size.
	fields := slices.ContainsFunc(s.subs, func(sub Substitution) bool { return len(sub.Fields) > 0 })
	scanBody := fields && r.Body != nil && r.Body != http.NoBody && !isUpgrade(r)
	if scanBody {
		// The rule depends on the request alone, never on whether it holds a placeholder: a body the proxy
		// cannot read must not slip a placeholder through, and must not depend on its content.
		if contentCoded(r) {
			return nil, nil, http.StatusUnsupportedMediaType, "request body is compressed (Content-Encoding) and cannot be scanned for placeholders"
		}
		const tooLarge = "request body over 1 MiB cannot be scanned for placeholders"
		if r.ContentLength > maxScannedBody {
			return nil, nil, http.StatusRequestEntityTooLarge, tooLarge
		}
		var err error
		data, err = io.ReadAll(io.LimitReader(r.Body, maxScannedBody+1))
		_ = r.Body.Close() // read only
		if len(data) > maxScannedBody {
			return nil, nil, http.StatusRequestEntityTooLarge, tooLarge
		}
		if err != nil {
			return nil, nil, http.StatusBadRequest, "could not read the request body"
		}
	}
	// A value that cannot travel in a header is refused before anything is swapped.
	for name, values := range r.Header {
		for _, value := range values {
			probe := &swap{s: s, swapped: make([]bool, len(s.subs)), found: make([]bool, len(s.subs))}
			if strings.ContainsAny(probe.header(name, value), "\r\n") {
				return nil, nil, http.StatusInternalServerError, "a secret value contains a line break and cannot be sent in a header"
			}
		}
	}

	for name, values := range r.Header {
		for i, value := range values {
			values[i] = w.header(name, value)
		}
	}
	w.note(r.URL.EscapedPath())
	w.note(r.URL.RawQuery)
	if !scanBody {
		return
	}

	w.note(string(data))
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case mediaType == "application/x-www-form-urlencoded":
		data = w.form(data)
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		data = w.json(data)
	}
	// The body was fully read: send it with its own length, never chunked.
	r.TransferEncoding = nil
	r.ContentLength = int64(len(data))
	if len(data) == 0 {
		r.Body = http.NoBody
		r.Header.Del("Content-Length")
	} else {
		r.Body = io.NopCloser(bytes.NewReader(data))
		r.Header.Set("Content-Length", strconv.Itoa(len(data)))
	}
	return
}

// form swaps the values of the fields of a form body that name them and are exactly a placeholder; every other byte stays
// as it was.
func (w *swap) form(data []byte) []byte {
	if !strictForm(data) {
		return data
	}
	pairs := strings.Split(string(data), "&")
	for i, pair := range pairs {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		name, err := url.QueryUnescape(key)
		if err != nil {
			continue
		}
		plain, err := url.QueryUnescape(value)
		if err != nil {
			continue
		}
		if swapped, ok := w.whole(plain, fieldAllowed(name), url.QueryEscape); ok {
			pairs[i] = key + "=" + swapped
		}
	}
	return []byte(strings.Join(pairs, "&"))
}

// json swaps the string values, at any depth, of the members of a JSON body that name them and are exactly a placeholder;
// every other byte stays as it was. A body that is not valid JSON is sent as it is.
func (w *swap) json(data []byte) []byte {
	type frame struct {
		object, key bool // key: the next string of the object is a member's name
		name        string
	}
	type span struct {
		start, end  int
		name, value string
	}
	var stack []frame
	var spans []span
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		start := int(decoder.InputOffset())
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return data
		}
		end := int(decoder.InputOffset())
		top := len(stack) - 1
		switch token := token.(type) {
		case json.Delim:
			switch token {
			case '{':
				stack = append(stack, frame{object: true, key: true})
			case '[':
				stack = append(stack, frame{})
			default:
				stack = stack[:top]
				if top > 0 && stack[top-1].object {
					stack[top-1].key = true
				}
			}
			continue
		case string:
			if top >= 0 && stack[top].object && stack[top].key {
				stack[top].name, stack[top].key = token, false
				continue
			}
			if top >= 0 && stack[top].object {
				if quote := bytes.IndexByte(data[start:end], '"'); quote >= 0 {
					spans = append(spans, span{start + quote, end, stack[top].name, token})
				}
			}
		}
		if top >= 0 && stack[top].object {
			stack[top].key = true
		}
	}
	if spans == nil {
		return data
	}
	var out bytes.Buffer
	last := 0
	for _, span := range spans {
		out.Write(data[last:span.start])
		if swapped, ok := w.whole(span.value, fieldAllowed(span.name), jsonEscape); ok {
			out.WriteString(`"` + swapped + `"`)
		} else {
			out.Write(data[span.start:span.end])
		}
		last = span.end
	}
	out.Write(data[last:])
	return out.Bytes()
}

// contentCoded reports whether a request body has a content coding other than identity: compressed, so the proxy
// cannot read it. The proxy answers 415 with acceptIdentityOnly, as RFC 9110 says.
func contentCoded(r *http.Request) bool {
	for _, encoding := range r.Header.Values("Content-Encoding") {
		for _, token := range strings.Split(encoding, ",") {
			if token = strings.TrimSpace(token); token != "" && !strings.EqualFold(token, "identity") {
				return true
			}
		}
	}
	return false
}

// acceptIdentityOnly says, on the 415 that refuses a compressed request body, which content codings the proxy accepts:
// none (RFC 9110, 15.5.16 and 12.5.3).
func acceptIdentityOnly(w http.ResponseWriter) {
	w.Header().Set("Accept-Encoding", "identity")
}

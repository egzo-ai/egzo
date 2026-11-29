// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	phA = "egzo-ph-0123456789abcdef0123456789abcdef"
	phB = "egzo-ph-fedcba9876543210fedcba9876543210"
)

// awkward values: every one of them breaks a naive swap in some place.
var awkward = []string{
	`pa"ss`, `a&b=c`, `1+1 = 2`, `100%`, `a b`, `x/y/../z`, `héllo ☃ 日本`, `<tag>&amp;`, `back\slash`, `plain`,
}

type seenRequest struct {
	path, rawQuery, rawPath, contentLength string
	contentLen                             int64
	chunked                                bool
	header                                 http.Header
	body                                   string
}

// swapRig has an upstream that records what it receives.
func swapRig(t *testing.T, services ...Service) (*rig, func() seenRequest) {
	t.Helper()
	var last seenRequest
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		data, _ := io.ReadAll(req.Body)
		last = seenRequest{path: req.URL.Path, rawPath: req.URL.EscapedPath(), rawQuery: req.URL.RawQuery,
			contentLength: req.Header.Get("Content-Length"), contentLen: req.ContentLength,
			chunked: len(req.TransferEncoding) > 0, header: req.Header.Clone(), body: string(data)}
		io.WriteString(w, "echo "+phA+" "+req.URL.RawQuery)
	})
	r.setPolicy("coder", "tok", nil, services...)
	return r, func() seenRequest { return last }
}

// ph is a placeholder service whose secret goes in the field password (form or JSON) and the header X-Site-Key.
func ph(secret string) Service {
	return Service{Name: "site", Hosts: []string{"example.com"}, Placeholder: phA, Secret: secret, Fields: []string{"password"}, Headers: []string{"X-Site-Key"}}
}

func do(t *testing.T, r *rig, method, target, contentType string, bodyReader io.Reader, headers ...string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, target, bodyReader)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response, err := r.client("coder", "tok", r.ca.Cert).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func TestPlaceholderInAHeaderIsSwapped(t *testing.T) {
	r, seen := swapRig(t, ph("s3cret"))
	body(t, do(t, r, "GET", "https://example.com/", "", nil, "X-Site-Key", "pre-"+phA+"-post", "X-Other", "keep"))
	if got := seen().header.Get("X-Site-Key"); got != "pre-s3cret-post" {
		t.Errorf("header = %q", got)
	}
	if got := seen().header.Get("X-Other"); got != "keep" {
		t.Errorf("other header = %q", got)
	}
}

func TestHeaderValueIsRaw(t *testing.T) {
	value := `a"b&c d%`
	r, seen := swapRig(t, ph(value))
	body(t, do(t, r, "GET", "https://example.com/", "", nil, "X-Site-Key", phA))
	if got := seen().header.Get("X-Site-Key"); got != value {
		t.Errorf("header = %q, want %q", got, value)
	}
}

func TestSecretWithALineBreakIsNeverSentInAHeader(t *testing.T) {
	r, _ := swapRig(t, ph("a\r\nInjected: yes"))
	response := do(t, r, "GET", "https://example.com/", "", nil, "X-Site-Key", phA)
	text := body(t, response)
	if response.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", response.StatusCode)
	}
	if r.requests() != 0 {
		t.Error("the request was forwarded")
	}
	if strings.Contains(text, "Injected") || strings.Contains(r.audit.String(), "Injected") {
		t.Error("the value leaked")
	}
	if !strings.Contains(r.audit.String(), `"decision":"deny"`) {
		t.Errorf("audit:\n%s", r.audit.String())
	}
}

func TestSecretWithALineBreakIsFineInABody(t *testing.T) {
	r, seen := swapRig(t, ph("a\nb"))
	body(t, do(t, r, "POST", "https://example.com/", "application/json", strings.NewReader(`{"password":"`+phA+`"}`)))
	if seen().body != `{"password":"a\nb"}` {
		t.Errorf("body %q", seen().body)
	}
}

// A site echoes some fields back (a user name, a search, a saved comment): a placeholder typed there would hand the
// secret to whoever reads the page. It is swapped only in the fields and headers its service names.
func TestAPlaceholderIsSwappedOnlyInTheFieldsAndHeadersOfItsService(t *testing.T) {
	r, seen := swapRig(t, ph("s3cret"))
	body(t, do(t, r, "POST", "https://example.com/search/"+phA+"?q="+phA, "application/x-www-form-urlencoded",
		strings.NewReader("username="+phA+"&password="+phA+"&comment=hi+"+phA+"&passwords="+phA), "X-Site-Key", phA, "X-Other", phA, "Cookie", "c="+phA))
	got := seen()
	form, _ := url.ParseQuery(got.body)
	if form.Get("password") != "s3cret" || got.header.Get("X-Site-Key") != "s3cret" {
		t.Errorf("not swapped where the service says: %+v", got)
	}
	if form.Get("username") != phA || form.Get("comment") != "hi "+phA || form.Get("passwords") != phA || got.path != "/search/"+phA ||
		got.rawQuery != "q="+phA || got.header.Get("X-Other") != phA || got.header.Get("Cookie") != "c="+phA {
		t.Errorf("swapped outside the service's fields and headers: %+v", got)
	}

	body(t, do(t, r, "POST", "https://example.com/login", "application/json",
		strings.NewReader(`{"username":"`+phA+`","password":"`+phA+`","user":{"password":"`+phA+`","bio":"`+phA+`"},"list":["`+phA+`"],"`+phA+`":"password"}`)))
	var parsed map[string]any
	if err := json.Unmarshal([]byte(seen().body), &parsed); err != nil {
		t.Fatalf("invalid JSON %q: %v", seen().body, err)
	}
	user := parsed["user"].(map[string]any)
	if parsed["password"] != "s3cret" || user["password"] != "s3cret" {
		t.Errorf("a JSON field password was not swapped: %s", seen().body)
	}
	if parsed["username"] != phA || user["bio"] != phA || parsed["list"].([]any)[0] != phA || parsed[phA] != "password" {
		t.Errorf("swapped outside the field password: %s", seen().body)
	}

	for _, contentType := range []string{"text/plain", "application/octet-stream", "", "multipart/form-data; boundary=x"} {
		body(t, do(t, r, "POST", "https://example.com/", contentType, strings.NewReader("password="+phA)))
		if seen().body != "password="+phA {
			t.Errorf("%q: swapped in a body that has no fields: %q", contentType, seen().body)
		}
	}
	for _, line := range strings.Split(r.audit.String(), "\n") {
		if strings.Contains(line, "s3cret") {
			t.Errorf("the audit holds the secret: %s", line)
		}
	}
}

// A header name is matched without case, as HTTP does; a field name is matched exactly.
func TestHeaderNamesMatchWithoutCaseAndFieldNamesExactly(t *testing.T) {
	r, seen := swapRig(t, ph("s"))
	body(t, do(t, r, "POST", "https://example.com/", "application/x-www-form-urlencoded", strings.NewReader("Password="+phA+"&pass%77ord="+phA), "x-site-key", phA))
	form, _ := url.ParseQuery(seen().body)
	if seen().header.Get("X-Site-Key") != "s" || form.Get("Password") != phA || form.Get("password") != "s" {
		t.Errorf("got %+v", seen())
	}
}

func TestPlaceholderInAFormBodyIsPercentEncoded(t *testing.T) {
	for _, value := range awkward {
		r, seen := swapRig(t, ph(value))
		body(t, do(t, r, "POST", "https://example.com/login", "application/x-www-form-urlencoded", strings.NewReader("user=me&password="+phA+"&z=1")))
		form, err := url.ParseQuery(seen().body)
		if err != nil || form.Get("password") != value || form.Get("user") != "me" || form.Get("z") != "1" {
			t.Errorf("value %q: body %q parsed %v, %v", value, seen().body, form, err)
		}
	}
}

func TestFormContentTypeWithParameters(t *testing.T) {
	r, seen := swapRig(t, ph("a&b"))
	body(t, do(t, r, "POST", "https://example.com/", "Application/X-WWW-Form-Urlencoded; charset=UTF-8", strings.NewReader("password="+phA)))
	if seen().body != "password=a%26b" {
		t.Errorf("body = %q", seen().body)
	}
}

func TestPlaceholderInAJSONBodyIsEscaped(t *testing.T) {
	for _, contentType := range []string{"application/json", "application/json; charset=utf-8", "application/vnd.api+json"} {
		for _, value := range awkward {
			r, seen := swapRig(t, ph(value))
			body(t, do(t, r, "POST", "https://example.com/login", contentType, strings.NewReader(`{"user":"me","password":"`+phA+`","n":1}`)))
			var parsed map[string]any
			if err := json.Unmarshal([]byte(seen().body), &parsed); err != nil {
				t.Errorf("%s %q: invalid JSON %q: %v", contentType, value, seen().body, err)
				continue
			}
			if parsed["password"] != value || parsed["user"] != "me" || parsed["n"] != float64(1) {
				t.Errorf("%s %q: got %v", contentType, value, parsed)
			}
			if strings.Contains(value, "<") && strings.Contains(seen().body, `\u003c`) {
				t.Errorf("HTML-escaped: %q", seen().body)
			}
		}
	}
}

func TestEachPlaceholderIsSwappedInTheFieldsOfItsOwnService(t *testing.T) {
	second := Service{Name: "other", Hosts: []string{"example.com"}, Placeholder: phB, Secret: "two&", Fields: []string{"pin", "password"}, Headers: []string{"X-B"}}
	r, seen := swapRig(t, ph("one"), second)
	body(t, do(t, r, "POST", "https://example.com/", "application/x-www-form-urlencoded",
		strings.NewReader("password="+phA+"&password="+phA+"-"+phB+"&pin="+phB+"&pin="+phA), "X-Site-Key", phA+phB, "X-B", phB+phA))
	got := seen()
	// a field is swapped only when its whole value is a placeholder (TestABodyThatReadsAsSomethingElseToTheServerGetsNoSecret)
	if got.body != "password=one&password="+phA+"-"+phB+"&pin=two%26&pin="+phA || got.header.Get("X-Site-Key") != "one"+phB || got.header.Get("X-B") != "two&"+phA {
		t.Errorf("got %+v", got)
	}
}

func TestASecretContainingAPlaceholderIsNotSwappedAgain(t *testing.T) {
	second := Service{Name: "other", Hosts: []string{"example.com"}, Placeholder: phB, Secret: "B", Fields: []string{"password"}}
	r, seen := swapRig(t, ph(phB), second)
	body(t, do(t, r, "POST", "https://example.com/", "application/x-www-form-urlencoded", strings.NewReader("password="+phA)))
	if seen().body != "password="+phB {
		t.Errorf("body = %q", seen().body)
	}
}

func TestContentLengthMatchesTheSwappedBody(t *testing.T) {
	r, seen := swapRig(t, ph("a much longer secret value than the placeholder is, ☃"))
	payload := `{"password":"` + phA + `"}`
	body(t, do(t, r, "POST", "https://example.com/", "application/json", strings.NewReader(payload)))
	got := seen()
	want := `{"password":"a much longer secret value than the placeholder is, ☃"}`
	if got.body != want || got.contentLength != strconv.Itoa(len(want)) || got.contentLen != int64(len(want)) || got.chunked {
		t.Errorf("got %+v", got)
	}
	// A shorter secret shrinks it.
	r, seen = swapRig(t, ph("s"))
	body(t, do(t, r, "POST", "https://example.com/", "application/json", strings.NewReader(payload)))
	if got := seen(); got.body != `{"password":"s"}` || got.contentLength != "16" {
		t.Errorf("got %+v", got)
	}
}

func TestChunkedRequestBodyIsSwappedAndSentWithItsLength(t *testing.T) {
	r, seen := swapRig(t, ph("secret"))
	// A reader that is not a known type has no length: the client sends it chunked.
	reader := io.MultiReader(strings.NewReader("password="), strings.NewReader(phA))
	body(t, do(t, r, "POST", "https://example.com/", "application/x-www-form-urlencoded", reader))
	got := seen()
	if got.body != "password=secret" || got.contentLength != "15" || got.chunked {
		t.Errorf("got %+v", got)
	}
}

func TestBodylessAndEmptyRequestsPass(t *testing.T) {
	r, seen := swapRig(t, ph("secret"))
	response := do(t, r, "GET", "https://example.com/", "", nil)
	body(t, response)
	if response.StatusCode != 200 {
		t.Errorf("status = %d", response.StatusCode)
	}
	response = do(t, r, "POST", "https://example.com/", "text/plain", strings.NewReader(""))
	body(t, response)
	if response.StatusCode != 200 || seen().body != "" {
		t.Errorf("status = %d, body %q", response.StatusCode, seen().body)
	}
}

func TestBodyOverOneMiBIsRefusedWithAKnownLength(t *testing.T) {
	r, _ := swapRig(t, ph("secret"))
	big := strings.Repeat("a", 1<<20+1)
	response := do(t, r, "POST", "https://example.com/", "text/plain", strings.NewReader(big))
	text := body(t, response)
	if response.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(text, "1 MiB") {
		t.Errorf("status %d, %q", response.StatusCode, text)
	}
	if r.requests() != 0 {
		t.Error("forwarded")
	}
	assertDeny(t, r, "1 MiB")
}

func TestBodyOverOneMiBIsRefusedWithAnUnknownLength(t *testing.T) {
	r, _ := swapRig(t, ph("secret"))
	big := io.MultiReader(strings.NewReader(strings.Repeat("a", 1<<20)), strings.NewReader("b"))
	response := do(t, r, "POST", "https://example.com/", "text/plain", big)
	text := body(t, response)
	if response.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(text, "1 MiB") {
		t.Errorf("status %d, %q", response.StatusCode, text)
	}
	if r.requests() != 0 {
		t.Error("forwarded")
	}
}

func TestBodyOfExactlyOneMiBPasses(t *testing.T) {
	r, seen := swapRig(t, ph("secret"))
	exact := strings.Repeat("a", 1<<20)
	response := do(t, r, "POST", "https://example.com/", "text/plain", io.MultiReader(strings.NewReader(exact)))
	body(t, response)
	if response.StatusCode != 200 || len(seen().body) != 1<<20 {
		t.Errorf("status %d, len %d", response.StatusCode, len(seen().body))
	}
}

func TestCompressedBodyIsRefusedWhetherOrNotItHoldsAPlaceholder(t *testing.T) {
	for _, encoding := range []string{"gzip", "br", "identity, gzip"} {
		r, _ := swapRig(t, ph("secret"))
		response := do(t, r, "POST", "https://example.com/", "text/plain", strings.NewReader("nothing here"), "Content-Encoding", encoding)
		text := body(t, response)
		if response.StatusCode != http.StatusUnsupportedMediaType || !strings.Contains(text, "compressed") || response.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("%s: status %d, %q, Accept-Encoding %q (RFC 9110 names the codings accepted)", encoding, response.StatusCode, text, response.Header.Get("Accept-Encoding"))
		}
		if r.requests() != 0 {
			t.Error("forwarded")
		}
		assertDeny(t, r, "compressed")
	}
}

func TestIdentityEncodingIsFine(t *testing.T) {
	r, seen := swapRig(t, ph("secret"))
	body(t, do(t, r, "POST", "https://example.com/", "application/x-www-form-urlencoded", strings.NewReader("password="+phA), "Content-Encoding", "identity"))
	if seen().body != "password=secret" {
		t.Errorf("body = %q", seen().body)
	}
}

func TestBodyLimitsOnlyApplyToPlaceholderHosts(t *testing.T) {
	r, seen := swapRig(t, Service{Name: "api", Hosts: []string{"example.com"}, Header: "x-api-key", Secret: "k"})
	big := strings.Repeat("a", 2<<20)
	response := do(t, r, "POST", "https://example.com/", "text/plain", strings.NewReader(big), "Content-Encoding", "gzip")
	body(t, response)
	if response.StatusCode != 200 || len(seen().body) != len(big) {
		t.Errorf("status %d: an inject-only host must not be scanned", response.StatusCode)
	}
}

func TestAnotherHostIsUntouched(t *testing.T) {
	r, seen := swapRig(t, ph("secret"))
	r.setPolicy("coder", "tok", []string{"sub.example.com"}, ph("secret"))
	// sub.example.com is tunnelled, never swapped: the client trusts the upstream's own certificate.
	request, _ := http.NewRequest("POST", "https://sub.example.com/?q="+phA, strings.NewReader(phA))
	response, err := r.client("coder", "tok", r.upstream.Certificate()).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body(t, response)
	if seen().body != phA || seen().rawQuery != "q="+phA {
		t.Errorf("a placeholder was swapped for another host: %+v", seen())
	}
}

func TestAnotherProfileIsUntouched(t *testing.T) {
	r, seen := swapRig(t, ph("secret"))
	r.proxy.SetPolicy(&Policy{Hash: "h", Profiles: map[string]Profile{
		"coder":    {Services: []Service{ph("secret")}},
		"reviewer": {Services: []Service{{Name: "docs", Hosts: []string{"example.com"}, Inspect: true}}},
	}})
	if err := r.proxy.BindAgent("reviewer", Binding{Instance: testInstance, Token: "rtok", Profile: "reviewer"}); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest("POST", "https://example.com/", strings.NewReader(phA))
	request.Header.Set("X-Site-Key", phA)
	response, err := r.client("reviewer", "rtok", r.ca.Cert).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body(t, response)
	if seen().body != phA || seen().header.Get("X-Site-Key") != phA {
		t.Errorf("swapped for a profile without the service: %+v", seen())
	}
}

func TestResponsesAreNeverSwapped(t *testing.T) {
	r, _ := swapRig(t, ph("secret"))
	response := do(t, r, "GET", "https://example.com/?a="+phA, "", nil)
	if got := body(t, response); got != "echo "+phA+" a="+phA {
		t.Errorf("response = %q", got)
	}
}

func TestAuditNeverHoldsASecretABodyOrAQuery(t *testing.T) {
	secret := "SUPER-SECRET-VALUE"
	r, _ := swapRig(t, ph(secret))
	body(t, do(t, r, "POST", "https://example.com/p/"+phA+"?q=hidden-query", "text/plain", strings.NewReader("hidden-body "+phA)))
	big := strings.Repeat("hidden-body", 1<<17)
	body(t, do(t, r, "POST", "https://example.com/p?q=hidden-query", "text/plain", strings.NewReader(big)))
	log := r.audit.String()
	for _, leak := range []string{secret, "hidden-query", "hidden-body"} {
		if strings.Contains(log, leak) {
			t.Errorf("the audit log holds %q:\n%s", leak, log)
		}
	}
	if !strings.Contains(log, `"mode":"inject"`) || !strings.Contains(log, `"path":"/p/`+phA+`"`) {
		t.Errorf("audit should log the path as the agent wrote it:\n%s", log)
	}
}

func TestPlaceholderHostsAreInterceptedLikeInjectHosts(t *testing.T) {
	r, _ := swapRig(t, ph("secret"))
	body(t, do(t, r, "GET", "https://example.com/", "", nil))
	if !strings.Contains(r.audit.String(), `"mode":"inject"`) {
		t.Errorf("audit:\n%s", r.audit.String())
	}
}

func TestDecideCollectsPlaceholdersFromEveryServiceOfTheHost(t *testing.T) {
	profile := Profile{Services: []Service{
		{Name: "a", Hosts: []string{"example.com"}, Placeholder: phA, Secret: "1", Fields: []string{"password"}},
		{Name: "b", Hosts: []string{"*.example.com", "example.com"}, Placeholder: phB, Secret: "2", Headers: []string{"X-Key"}},
		{Name: "c", Hosts: []string{"unrelated.org"}, Placeholder: "egzo-ph-zzzz", Secret: "3"},
	}}
	decision := profile.Decide("example.com")
	if !decision.Allowed || decision.Service != "a" || decision.Inject != nil || len(decision.Substitutions) != 2 ||
		!reflect.DeepEqual(decision.Substitutions[0], Substitution{Service: "a", Placeholder: phA, Secret: "1", Fields: []string{"password"}}) ||
		!reflect.DeepEqual(decision.Substitutions[1], Substitution{Service: "b", Placeholder: phB, Secret: "2", Headers: []string{"X-Key"}}) {
		t.Errorf("decision = %+v", decision)
	}
	if got := profile.Decide("x.example.com"); len(got.Substitutions) != 1 || got.Substitutions[0].Secret != "2" {
		t.Errorf("wildcard decision = %+v", got)
	}
	if got := profile.Decide("nothing.net"); got.Allowed || len(got.Substitutions) != 0 {
		t.Errorf("decision = %+v", got)
	}
}

func TestJSONEscapeLeavesHTMLAlone(t *testing.T) {
	if got := jsonEscape(`<a href="x">&</a>`); got != `<a href=\"x\">&</a>` {
		t.Errorf("got %q", got)
	}
	var buf bytes.Buffer
	buf.WriteString(jsonEscape("tab\t☃\u2028"))
	if strings.ContainsAny(buf.String(), "\t") {
		t.Errorf("got %q", buf.String())
	}
}

// assertDeny checks that the audit log holds a deny event whose reason contains text.
func assertDeny(t *testing.T, r *rig, text string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(r.audit.String()), "\n") {
		var event Event
		if json.Unmarshal([]byte(line), &event) == nil && event.Decision == OutcomeDeny && event.Host == "example.com" &&
			event.Agent == "coder" && event.Reason.Code == CodePlaceholder && strings.Contains(event.Reason.Text, text) {
			return
		}
	}
	t.Errorf("no deny event with %q:\n%s", text, r.audit.String())
}

func TestARefusalNeverCarriesTheSecretBack(t *testing.T) {
	const secret = "REAL-SECRET-VALUE"
	cases := map[string]func(r *rig) *http.Response{
		"Content-Encoding": func(r *rig) *http.Response {
			return do(t, r, "POST", "https://example.com/", "text/plain", strings.NewReader("x"), "Content-Encoding", phA)
		},
		"other headers": func(r *rig) *http.Response {
			return do(t, r, "POST", "https://example.com/", "text/plain", strings.NewReader("x"),
				"Content-Encoding", "gzip", "X-Other", phA)
		},
		"url": func(r *rig) *http.Response {
			return do(t, r, "POST", "https://example.com/"+phA+"?k="+phA, "text/plain",
				strings.NewReader(strings.Repeat("a", 1<<20+1)), "X-Other", phA)
		},
	}
	for name, run := range cases {
		r, _ := swapRig(t, ph(secret))
		response := run(r)
		text := body(t, response)
		if response.StatusCode != http.StatusUnsupportedMediaType && response.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: status %d, %q", name, response.StatusCode, text)
		}
		if r.requests() != 0 {
			t.Errorf("%s: forwarded", name)
		}
		// The audit log keeps the path as the agent wrote it, so the token may be there; the secret never.
		if strings.Contains(text, secret) || strings.Contains(text, phA) || strings.Contains(r.audit.String(), secret) {
			t.Errorf("%s: a refusal holds the secret or the token:\n%s\n%s", name, text, r.audit.String())
		}
		if strings.Contains(r.audit.String(), `"reason":"`) && strings.Contains(strings.Join(auditReasons(r), ""), phA) {
			t.Errorf("%s: a reason holds the token", name)
		}
	}
}

func TestUpgradeHeaderWithoutConnectionUpgradeIsStillBodyChecked(t *testing.T) {
	r, _ := swapRig(t, ph("secret"))
	big := strings.Repeat("a", 1<<20+1)
	response := do(t, r, "POST", "https://example.com/", "text/plain", strings.NewReader(big), "Upgrade", "websocket")
	body(t, response)
	if response.StatusCode != http.StatusRequestEntityTooLarge || r.requests() != 0 {
		t.Errorf("status %d, forwarded %d", response.StatusCode, r.requests())
	}
	r, seen := swapRig(t, ph("secret"))
	body(t, do(t, r, "POST", "https://example.com/", "application/x-www-form-urlencoded", strings.NewReader("password="+phA), "Upgrade", "websocket"))
	if seen().body != "password=secret" {
		t.Errorf("body = %q", seen().body)
	}
}

func TestIsUpgradeNeedsTheConnectionToken(t *testing.T) {
	for header, want := range map[string]bool{"": false, "keep-alive": false, "Upgrade": true, "keep-alive, upgrade": true} {
		r, _ := http.NewRequest("POST", "http://x/", nil)
		r.Header.Set("Upgrade", "websocket")
		if header != "" {
			r.Header.Set("Connection", header)
		}
		if got := isUpgrade(r); got != want {
			t.Errorf("Connection %q: %v", header, got)
		}
	}
}

func auditReasons(r *rig) []string {
	var reasons []string
	for _, line := range strings.Split(r.audit.String(), "\n") {
		var event Event
		if json.Unmarshal([]byte(line), &event) == nil && event.Reason != nil {
			reasons = append(reasons, event.Reason.Text)
		}
	}
	return reasons
}

func TestTheAuditNamesTheServicesWhosePlaceholderWasSwappedAndOnlyThose(t *testing.T) {
	other := Service{Name: "other", Hosts: []string{"example.com"}, Placeholder: phB, Secret: "2", Headers: []string{"X-Key"}}
	r, _ := swapRig(t, ph("1"), other)
	body(t, do(t, r, "POST", "https://example.com/a", "application/json", strings.NewReader(`{"password":"`+phA+`"}`), "X-Key", phB))
	body(t, do(t, r, "GET", "https://example.com/b", "", nil, "X-Site-Key", phA, "X-Key", "none"))
	body(t, do(t, r, "GET", "https://example.com/c", "", nil))
	got := map[string][]string{}
	for _, event := range auditEvents(t, r.audit.String()) {
		if event.Kind == KindRequest {
			got[event.Path] = event.Substituted
		}
	}
	if !slices.Equal(got["/a"], []string{"site", "other"}) || !slices.Equal(got["/b"], []string{"site"}) || got["/c"] != nil {
		t.Errorf("substituted = %v", got)
	}
}

// A placeholder sent outside the fields and headers of its service goes as it is, and the audit says so (never where it
// was, which may be the query or the body): the operator sees why a login failed.
func TestThePlaceholderOutsideItsFieldsIsSentAsItIsAndTheAuditSaysSo(t *testing.T) {
	r, _ := swapRig(t, ph("1"))
	body(t, do(t, r, "POST", "https://example.com/login", "application/x-www-form-urlencoded", strings.NewReader("username="+phA)))
	var reasons []*Reason
	for _, event := range auditEvents(t, r.audit.String()) {
		if event.Kind == KindRequest && event.Path == "/login" {
			reasons = append(reasons, event.Reason)
		}
	}
	if len(reasons) != 1 || reasons[0] == nil || reasons[0].Code != CodeOutsideFields || !strings.Contains(reasons[0].Text, "site") || strings.Contains(reasons[0].Text, "username") {
		t.Errorf("reasons = %+v", reasons)
	}
}

// A server may read a body otherwise than its Content-Type says: as JSON whatever the type (a handler that decodes the body
// without looking), or a form split on ";" too. A body built to read as one thing to the proxy and as another to the server
// must not get the secret into a field the server echoes back.
func TestABodyThatReadsAsSomethingElseToTheServerGetsNoSecret(t *testing.T) {
	cases := []struct{ contentType, body string }{
		{"application/x-www-form-urlencoded", `{"username":"x&password=` + phA + `&b=","c":1}`},
		{"application/x-www-form-urlencoded", `password=` + phA + `;username=` + phA},
		{"application/x-www-form-urlencoded", `password=x;username=` + phA},
		{"application/json", `{"password":"&username=` + phA + `"}`},
		{"application/json", `{"password":"` + phA + `;username=` + phA + `"}`},
	}
	for _, c := range cases {
		r, seen := swapRig(t, ph("s3cr3t"))
		body(t, do(t, r, "POST", "https://example.com/", c.contentType, strings.NewReader(c.body)))
		if strings.Contains(seen().body, "s3cr3t") {
			t.Errorf("%s %s: the secret reached the server as %s", c.contentType, c.body, seen().body)
		}
	}
}

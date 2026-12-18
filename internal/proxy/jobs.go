// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
)

const (
	// JobSecretsPath is where a job fetches the secrets of the request it was approved for, with its proxy credentials in
	// Proxy-Authorization and the hash of that request in JobRequestHeader. The proxy serves it itself, on the listener
	// HTTPS_PROXY names: no host is reached, and the method is POST so that nothing caches it.
	JobSecretsPath = "/v1/job/secrets"
	// JobRequestHeader carries the hash of the request the job was approved for: the proxy serves the secrets only for the
	// request it minted the credential for, not for one edited or replayed afterwards.
	JobRequestHeader = "X-Egzo-Job-Request"
	// jobCredentialGrace is how long past its job's timeout a credential stays usable when the link never revoked it (a crashed
	// link): the backstop that keeps a forgotten credential from serving secrets or egress forever.
	jobCredentialGrace = 5 * time.Minute
)

// ErrJobConflict is a job id already approved for another request: a job id is approved once, and a second, different approval
// of the same id is refused rather than silently replacing the first.
var ErrJobConflict = errors.New("the job was already approved for another request")

// ErrJobSpent is a job id whose credential the proxy already held and ended, revoked or expired: an id names one run, so it is
// never approved again, and a tombstone keeps that true for as long as a credential of it could have lived.
var ErrJobSpent = fmt.Errorf("%w: its credential was revoked or expired", ErrJobConflict)

// JobRequest is what the link asks the proxy to mint when a person approves a job (#364, #366): the job's id, the job template
// it was approved under, the hash of the request, and the secrets and services the person approved. The proxy checks each
// against the loaded policy itself; the link never sends a secret value.
type JobRequest struct {
	// Job is the job's id: a ULID, like an instance's, so it never comes back. It names the credential and every audit event.
	Job string `json:"job"`
	// Template is the job template under jobs: of the project file.
	Template string `json:"template"`
	// Request is the hash of what was approved: the bundle's files, the main command, the secrets, the image and the profile.
	Request string `json:"request"`
	// Secrets and Services are the references and service names the request named, each of which the template must allow.
	Secrets  []string `json:"secrets,omitempty"`
	Services []string `json:"services,omitempty"`
}

// JobBinding is a job's proxy credential: the binding an agent gets, for a job. It lives in the proxy's memory from approval to
// the end of the run, and holds the job's own token, which the link puts in the job's container, never a secret value.
type JobBinding struct {
	ID       string    `json:"id"`
	Template string    `json:"template"`
	Request  string    `json:"request"`
	Profile  string    `json:"profile"`
	Secrets  []string  `json:"secrets,omitempty"`
	Services []string  `json:"services,omitempty"`
	Token    string    `json:"token"`
	Expires  time.Time `json:"expires"`
	// fetched is set by the one fetch of the approved secrets: a second is refused and audited.
	fetched bool
	// life is how long a credential of this job lives: its template's timeout and the grace, which is also how long the tombstone
	// of its end keeps the id from being approved again.
	life time.Duration
}

// JobSecrets is what a job fetches once: the values of the secrets its approved request named, by reference. It holds no service
// value: a service's credential is swapped for the job's stand-in, and the job never sees it.
type JobSecrets struct {
	Job      string            `json:"job"`
	Template string            `json:"template"`
	Secrets  map[string]string `json:"secrets"`
}

// BindJob mints a job's proxy credential for an approved request: it checks the id, the request hash, the job template and every
// secret and service the request named against the loaded policy, and makes a token for the job alone. Minting the same approval
// again returns the same credential, so a link that retries gets the same token and the job's one fetch stays one.
func (s *Server) BindJob(request JobRequest) (JobBinding, error) {
	policy := s.policy.Load()
	if policy == nil {
		return JobBinding{}, errors.New("no egress policy is loaded: run `egzo project up` first")
	}
	if !names.InstanceID(request.Job) {
		return JobBinding{}, fmt.Errorf("a job credential needs the job's id, a ULID (got %q)", clip(request.Job))
	}
	if !names.Hash(request.Request) {
		return JobBinding{}, fmt.Errorf("a job credential needs the hash of the approved request, 64 lowercase hex characters (got %q)", clip(request.Request))
	}
	template, ok := policy.Jobs[request.Template]
	if !ok {
		return JobBinding{}, fmt.Errorf("the loaded policy has no job template %q", clip(request.Template))
	}
	if _, ok := policy.Profiles[template.Profile]; !ok {
		return JobBinding{}, fmt.Errorf("job template %q runs under egress profile %q, which the loaded policy does not have", request.Template, template.Profile)
	}
	secrets, err := approvedSecrets(request.Secrets, template.Secrets)
	if err != nil {
		return JobBinding{}, fmt.Errorf("job template %q: %w", request.Template, err)
	}
	services, err := approvedServices(request.Services, template.Services)
	if err != nil {
		return JobBinding{}, fmt.Errorf("job template %q: %w", request.Template, err)
	}

	s.jobsMu.Lock()
	var expired []string
	defer func() {
		s.jobsMu.Unlock()
		s.closeJobsSSH(expired) // after the lock: closing connections takes sshMu, which trackSSH holds while it reads jobsMu
	}()
	// A credential the link never revoked ends at its own expiry, and its id stays spent: a new mint sweeps both maps, so the maps
	// stay what is live and what is still remembered.
	now := time.Now()
	expired = s.sweepLocked(now)
	if _, spent := s.jobTombs[request.Job]; spent {
		return JobBinding{}, fmt.Errorf("job %s: %w", request.Job, ErrJobSpent)
	}
	if existing := s.jobs[request.Job]; existing != nil {
		if existing.Template == request.Template && existing.Request == request.Request &&
			slices.Equal(existing.Secrets, secrets) && slices.Equal(existing.Services, services) {
			return *existing, nil
		}
		return JobBinding{}, fmt.Errorf("job %s: %w", request.Job, ErrJobConflict)
	}
	token, err := newJobToken()
	if err != nil {
		return JobBinding{}, fmt.Errorf("mint the job's token: %w", err)
	}
	life := jobCredentialLife(template)
	expires := time.Now().Add(life)
	s.jobs[request.Job] = &JobBinding{
		ID: request.Job, Template: request.Template, Request: request.Request, Profile: template.Profile,
		Secrets: secrets, Services: services, Token: token, Expires: expires, life: life,
	}
	return *s.jobs[request.Job], nil
}

// RevokeJob ends a job's credential, when its run ends (exit, timeout or kill): the token reaches nothing through the proxy again,
// and the id is spent for as long as a credential of it could have lived, so a later approval cannot mint it again. An unknown id
// is fine, so the end of a job that never started is not a failure.
func (s *Server) RevokeJob(id string) {
	s.jobsMu.Lock()
	job := s.jobs[id]
	s.revokeLocked(job, time.Now())
	s.jobsMu.Unlock()
	if job != nil {
		s.closeJobSSH(id)
	}
}

// revokeLocked ends a job under jobsMu: it forgets the credential and remembers the id for as long as the credential could have
// lived, so a link that retries an approval, or a container that replays a token, cannot re-arm the id.
func (s *Server) revokeLocked(job *JobBinding, now time.Time) {
	if job == nil {
		return
	}
	delete(s.jobs, job.ID)
	until := now.Add(job.life)
	if existing, ok := s.jobTombs[job.ID]; ok && existing.After(until) {
		until = existing
	}
	s.jobTombs[job.ID] = until
}

// sweepLocked forgets the credentials that expired, and the tombstones of ids whose credential could no longer live. It
// returns the ids of the jobs it expired, whose ssh connections the caller closes after releasing jobsMu.
func (s *Server) sweepLocked(now time.Time) []string {
	var expired []string
	for _, job := range s.jobs {
		if now.After(job.Expires) {
			expired = append(expired, job.ID)
			s.revokeLocked(job, now)
		}
	}
	for id, until := range s.jobTombs {
		if !now.Before(until) {
			delete(s.jobTombs, id)
		}
	}
	return expired
}

// closeJobsSSH closes the ssh connections of the expired jobs a sweep ended.
func (s *Server) closeJobsSSH(expired []string) {
	for _, id := range expired {
		s.closeJobSSH(id)
	}
}

// JobStandIns maps each service the job was approved for, and that swaps, to the job's stand-in for it: what the link puts in the
// job's container, one per approved service and no other. ok is false for a job that is not bound, or before a policy with the
// secret key is loaded.
func (s *Server) JobStandIns(id string) (standIns map[string]string, ok bool) {
	policy, keys := s.policy.Load(), s.keys.Load()
	s.jobsMu.RLock()
	job := s.jobs[id]
	var approved []string
	var known bool
	if job != nil {
		approved, known = liveJobServices(policy, job)
	}
	s.jobsMu.RUnlock()
	if policy == nil || keys == nil || job == nil || time.Now().After(job.Expires) || !known {
		return nil, false
	}
	standIns = map[string]string{}
	for _, service := range policy.Profiles[job.Profile].Services {
		if service.swaps() && slices.Contains(approved, service.Name) {
			standIns[service.Name] = StandIn(keys, job.ID, service.Name)
		}
	}
	return standIns, true
}

// liveJobServices is what a job is still approved for under the loaded policy: the services of its binding that its job template
// still allows. A reload that drops one ends that service's stand-in and OAuth injection at once, as it ends a secret the policy no
// longer holds; known is false when the policy no longer has the job template at all, which ends all of them.
func liveJobServices(policy *Policy, job *JobBinding) (services []string, known bool) {
	if policy == nil {
		return nil, false
	}
	template, ok := policy.Jobs[job.Template]
	if !ok {
		return nil, false
	}
	services = make([]string, 0, len(job.Services))
	for _, name := range job.Services {
		if slices.Contains(template.Services, name) {
			services = append(services, name)
		}
	}
	return services, true
}

// JobBindingOf returns a job's binding for the link that runs it: the token the job's container gets as its proxy credential. It is
// never an agent's credential and never a secret's value, and the operator socket is the only place it is readable.
func (s *Server) JobBindingOf(id string) (JobBinding, bool) {
	now := time.Now()
	s.jobsMu.RLock()
	current := s.jobs[id]
	var binding JobBinding
	if current != nil && now.Before(current.Expires) {
		binding = *current
	}
	s.jobsMu.RUnlock()
	return binding, binding.ID != ""
}

// BoundJobs lists the jobs whose credentials the proxy holds, sorted: a job that ended and was revoked is gone.
func (s *Server) BoundJobs() []string {
	now := time.Now()
	s.jobsMu.Lock()
	expired := s.sweepLocked(now)
	ids := make([]string, 0, len(s.jobs))
	for id := range s.jobs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	s.jobsMu.Unlock()
	s.closeJobsSSH(expired)
	return ids
}

// jobFor finds the job a proxy credential names: the same path as authenticate, for the other map. It returns a copy, so a caller
// reads the binding without the lock; the one fetch of the secrets takes the lock itself.
// isJob says whether id names a job the proxy holds or has ended and still remembers: a job's credential is a ULID like an
// agent's instance id, so a denial names it as claimed_job only when the id is one the proxy has known as a job.
func (s *Server) isJob(id string) bool {
	s.jobsMu.RLock()
	defer s.jobsMu.RUnlock()
	if _, ok := s.jobs[id]; ok {
		return true
	}
	_, ok := s.jobTombs[id]
	return ok
}

func (s *Server) jobFor(policy *Policy, id, token string) (*Profile, *JobBinding) {
	s.jobsMu.RLock()
	var job JobBinding
	current := s.jobs[id]
	if current != nil {
		job = *current
	}
	s.jobsMu.RUnlock()
	// No real token is this long: refuse before hashing, so a huge value costs nothing.
	if len(token) > maxToken {
		return nil, nil
	}
	// An unknown job takes the same path as a wrong token: the comparison always runs, on digests, so neither the answer's timing
	// nor the token's length tells which jobs exist.
	expected := sha256.Sum256([]byte(job.Token))
	given := sha256.Sum256([]byte(token))
	match := subtle.ConstantTimeCompare(expected[:], given[:]) == 1
	if current == nil || job.Token == "" || !match {
		return nil, nil
	}
	if time.Now().After(job.Expires) {
		s.RevokeJob(id) // the link never revoked it: the backstop ends it
		return nil, nil
	}
	profile, ok := policy.Profiles[job.Profile]
	if !ok {
		return nil, nil
	}
	return &profile, &job
}

// serveJobSecrets answers a job's one fetch of the secrets its approved request named. The credential must be the job's, the hash
// must be the approved request's, and the secrets are served once: every refusal, like the fetch itself, is audited as the job.
func (s *Server) serveJobSecrets(w http.ResponseWriter, r *http.Request) {
	c := newConn(s.audit, HTTP, r.RemoteAddr)
	c.userAgent = r.Header.Get("User-Agent")
	id, token, hasCredentials := proxyCredentials(r)
	if hasCredentials {
		c.claimsJob(id)
	}
	policy := s.policy.Load()
	if policy == nil {
		c.decide(KindFetch, OutcomeDeny, because(CodeNoPolicy, "no egress policy loaded: run `egzo project up`"))
		http.Error(w, "egzo: this proxy has no egress policy loaded (it was restarted): run `egzo project up`", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		c.decide(KindFetch, OutcomeDeny, because(CodeMethod, "the job secrets endpoint takes POST"))
		http.Error(w, "egzo: the job secrets endpoint takes POST", http.StatusMethodNotAllowed)
		return
	}
	if !hasCredentials {
		c.decide(KindFetch, OutcomeChallenge, because(CodeNoCredentials, "proxy credentials required"))
		w.Header().Set("Proxy-Authenticate", `Basic realm="egzo"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	_, job := s.jobFor(policy, id, token)
	if job == nil {
		c.decide(KindFetch, OutcomeDeny, because(CodeJob, "not the credential of a job the proxy holds, or it expired"))
		w.Header().Set("Proxy-Authenticate", `Basic realm="egzo"`)
		http.Error(w, "egzo: not a job's proxy credential", http.StatusProxyAuthRequired)
		return
	}
	c.fromJob(job.ID, job.Template, job.Profile)
	if given := r.Header.Get(JobRequestHeader); given != job.Request {
		c.decide(KindFetch, OutcomeDeny, because(CodeJobHash, "the request hash is not the one this job was approved for"))
		http.Error(w, "egzo: the request hash is not the one this job was approved for", http.StatusForbidden)
		return
	}
	values, reason := s.takeJobSecrets(policy, job)
	if reason != nil {
		c.log(Event{Kind: KindFetch, Decision: OutcomeDeny, Reason: reason})
		http.Error(w, "egzo: "+reason.Text, http.StatusForbidden)
		return
	}
	c.log(Event{Kind: KindFetch, Decision: OutcomeAllow, Status: http.StatusOK, Secrets: job.Secrets})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(JobSecrets{Job: job.ID, Template: job.Template, Secrets: values}) // the client went away: nothing to tell it
}

// takeJobSecrets marks the job's one fetch as used and returns the values of the approved secrets, under the lock, so that two
// fetches at once cannot both succeed. Under that same lock it checks that the binding is still the one that authenticated: a
// revoke and a re-mint of the same id for another request, or an expiry since, must not let the holder of the old token read the
// new approval's secrets or use up its one fetch. A policy that no longer holds an approved secret serves nothing rather than part.
func (s *Server) takeJobSecrets(policy *Policy, job *JobBinding) (map[string]string, *Reason) {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	now := time.Now()
	current := s.jobs[job.ID]
	if current == nil {
		return nil, because(CodeJob, "the job is no longer bound: its credential was revoked or ended")
	}
	expected := sha256.Sum256([]byte(current.Token))
	given := sha256.Sum256([]byte(job.Token))
	if subtle.ConstantTimeCompare(expected[:], given[:]) != 1 || current.Request != job.Request {
		return nil, because(CodeJob, "the job is no longer bound to this credential and request")
	}
	if now.After(current.Expires) {
		s.revokeLocked(current, now)
		return nil, because(CodeJob, "the job's credential has expired")
	}
	if current.fetched {
		return nil, because(CodeJobSecrets, "the secrets of this job were already fetched")
	}
	template, ok := policy.Jobs[current.Template]
	if !ok {
		return nil, because(CodeJobSecrets, "the policy no longer has the job template of this job")
	}
	values := make(map[string]string, len(current.Secrets))
	for _, ref := range current.Secrets {
		value, ok := template.Secrets[ref]
		if !ok {
			return nil, because(CodeJobSecrets, "the policy no longer holds a secret of this job")
		}
		values[ref] = value
	}
	current.fetched = true
	return values, nil
}

// approvedSecrets checks that every secret a request named is one the job template allows, and returns them sorted and once each.
func approvedSecrets(requested []string, allowed map[string]string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(requested))
	for _, ref := range requested {
		if _, ok := allowed[ref]; !ok {
			return nil, fmt.Errorf("secret %q is not one the job template allows", clip(ref))
		}
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	slices.Sort(out)
	return out, nil
}

// approvedServices checks that every service a request named is one the job template allows, and returns them sorted and once each.
func approvedServices(requested, allowed []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(requested))
	for _, name := range requested {
		if !slices.Contains(allowed, name) {
			return nil, fmt.Errorf("service %q is not one the job template allows", clip(name))
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// approvedDecision keeps of a job's decision only the services the job was approved for: another service of its profile, though
// it covers the host, is not the job's, so its stand-in, OAuth injection or endpoint is not either.
func approvedDecision(decision Decision, services []string) Decision {
	decision.Substitutions = approvedSubstitutions(decision.Substitutions, services)
	if decision.OAuth != nil && !slices.Contains(services, decision.OAuth.Service) {
		decision.OAuth = nil
	}
	endpoints := make([]Endpoint, 0, len(decision.Endpoints))
	for _, endpoint := range decision.Endpoints {
		if slices.Contains(services, endpoint.Service) {
			endpoints = append(endpoints, endpoint)
		}
	}
	decision.Endpoints = endpoints
	return decision
}

// approvedSubstitutions keeps the substitutions of the services the job was approved for: another service of its profile, though
// it covers the host, is not the job's.
func approvedSubstitutions(subs []Substitution, services []string) []Substitution {
	out := make([]Substitution, 0, len(subs))
	for _, sub := range subs {
		if slices.Contains(services, sub.Service) {
			out = append(out, sub)
		}
	}
	return out
}

// jobCredentialLife is how long a job's credential lives on its own: its template's timeout, and a grace for a link that dies
// before it revokes.
func jobCredentialLife(template JobPolicy) time.Duration {
	timeout := time.Duration(template.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Hour // the file always gives a timeout; this is for a policy made without one
	}
	return timeout + jobCredentialGrace
}

// newJobToken is a job's proxy token: 256 random bits, which nothing derives from the job or the project.
func newJobToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

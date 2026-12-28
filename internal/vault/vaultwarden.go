// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/egzo-ai/egzo/internal/vaultspec"
)

// VaultwardenCLIVersion is the Bitwarden CLI release the Vaultwarden backend is written against and tested with.
const VaultwardenCLIVersion = "2026.11.2"

var bwUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func readVaultwardenBackend(_ Settings, name, _ string, _ bool) (string, error) {
	return readVaultwarden(name)
}

func readVaultwarden(name string) (string, error) {
	itemName, field, found := vaultspec.SplitItemField(name)
	if !found || itemName == "" || field == "" {
		message := fmt.Sprintf("invalid vaultwarden secret name %q", name)
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Err: ErrUnreadable}
	}
	path, err := exec.LookPath("bw")
	if err != nil {
		message := fmt.Sprintf("`bw` was not found on PATH: %v", err)
		return "", &Error{State: StateUnreadable, Reason: message, Message: message, Global: true, Err: ErrUnavailable}
	}
	itemID, failure := resolveBWItem(path, itemName)
	if failure != nil {
		return "", failure
	}
	raw, failure := runBW(path, "get", "item", itemID)
	if failure != nil {
		return "", failure
	}
	var item bwItem
	if err := json.Unmarshal(raw, &item); err != nil {
		message := "bw get item returned invalid JSON"
		return "", &Error{State: StateUnreadable, Reason: message, Message: "vaultwarden: " + message, Err: ErrUnreadable}
	}
	if item.DeletedDate != nil {
		message := "item is in the trash"
		return "", &Error{State: StateMissing, Reason: message, Message: "vaultwarden: " + message, Err: ErrNotFound}
	}
	if item.Reprompt != 0 {
		message := "item requires master password re-prompt, which egzo does not support"
		return "", &Error{State: StateUnreadable, Reason: message, Message: "vaultwarden: " + message, Err: ErrDenied}
	}
	value, ok, failure := bwFieldValue(item, field)
	if failure != nil {
		return "", failure
	}
	if !ok {
		message := fmt.Sprintf("field %q is not present on this item", field)
		return "", &Error{State: StateMissing, Reason: message, Message: "vaultwarden: " + message, Err: ErrNotFound}
	}
	if value == "" {
		message := fmt.Sprintf("%v: Bitwarden field %s is empty", ErrEmpty, field)
		return "", &Error{State: StateEmpty, Message: "vaultwarden: " + message, Err: ErrEmpty}
	}
	return value, nil
}

type bwItemSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type bwURI struct {
	URI string `json:"uri"`
}

type bwField struct {
	Name     string  `json:"name"`
	Value    *string `json:"value"`
	Type     int     `json:"type"`
	LinkedID *int    `json:"linkedId"`
}

type bwLogin struct {
	Username *string `json:"username"`
	Password *string `json:"password"`
	TOTP     *string `json:"totp"`
	URIs     []bwURI `json:"uris"`
}

type bwSSHKey struct {
	PrivateKey     *string `json:"privateKey"`
	PublicKey      *string `json:"publicKey"`
	KeyFingerprint *string `json:"keyFingerprint"`
}

type bwCard struct {
	CardholderName *string `json:"cardholderName"`
	ExpMonth       *string `json:"expMonth"`
	ExpYear        *string `json:"expYear"`
	Code           *string `json:"code"`
	Brand          *string `json:"brand"`
	Number         *string `json:"number"`
}

type bwIdentity struct {
	Title          *string `json:"title"`
	FirstName      *string `json:"firstName"`
	MiddleName     *string `json:"middleName"`
	LastName       *string `json:"lastName"`
	Address1       *string `json:"address1"`
	Address2       *string `json:"address2"`
	Address3       *string `json:"address3"`
	City           *string `json:"city"`
	State          *string `json:"state"`
	PostalCode     *string `json:"postalCode"`
	Country        *string `json:"country"`
	Company        *string `json:"company"`
	Email          *string `json:"email"`
	Phone          *string `json:"phone"`
	SSN            *string `json:"ssn"`
	Username       *string `json:"username"`
	PassportNumber *string `json:"passportNumber"`
	LicenseNumber  *string `json:"licenseNumber"`
	FullName       *string `json:"fullName"`
}

type bwItem struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Type        int         `json:"type"`
	Reprompt    int         `json:"reprompt"`
	DeletedDate *string     `json:"deletedDate"`
	Notes       *string     `json:"notes"`
	Fields      []bwField   `json:"fields"`
	Login       *bwLogin    `json:"login"`
	SSHKey      *bwSSHKey   `json:"sshKey"`
	Card        *bwCard     `json:"card"`
	Identity    *bwIdentity `json:"identity"`
}

// resolveBWItem uses a UUID directly; an exact item name is looked up with `bw list items --search`, then matched
// exactly in Go. More than one item of that name is refused rather than picking one.
func resolveBWItem(path, item string) (string, *Error) {
	if bwUUID.MatchString(item) {
		return item, nil
	}
	raw, failure := runBW(path, "list", "items", "--search="+item)
	if failure != nil {
		return "", failure
	}
	var summaries []bwItemSummary
	if err := json.Unmarshal(raw, &summaries); err != nil {
		message := "bw list items returned invalid JSON"
		return "", &Error{State: StateUnreadable, Reason: message, Message: "vaultwarden: " + message, Err: ErrUnreadable}
	}
	var matches []string
	for _, summary := range summaries {
		if summary.Name == item {
			matches = append(matches, summary.ID)
		}
	}
	switch len(matches) {
	case 0:
		message := "item not found in the local vault cache; run `bw sync` if it is on the server"
		return "", &Error{State: StateMissing, Reason: message, Message: "vaultwarden: " + message, Err: ErrNotFound}
	case 1:
		if matches[0] == "" {
			message := "bw list items returned an item without an ID"
			return "", &Error{State: StateUnreadable, Reason: message, Message: "vaultwarden: " + message, Err: ErrUnreadable}
		}
		return matches[0], nil
	default:
		message := fmt.Sprintf("item name matches %d items; use the item UUID", len(matches))
		return "", &Error{State: StateUnreadable, Reason: message, Message: "vaultwarden: " + message, Err: ErrUnreadable}
	}
}

// bwFieldValue selects one field exactly. Built-in names are reserved for the item's built-in attributes; custom
// fields match their stored name exactly. A linked field resolves through its linkedId (login, card and identity
// targets are supported).
func bwFieldValue(item bwItem, field string) (value string, found bool, failure *Error) {
	switch field {
	case "notes":
		return derefString(item.Notes), true, nil
	case "username", "password", "totp", "uri":
		if item.Login == nil {
			return "", false, nil
		}
		switch field {
		case "username":
			return derefString(item.Login.Username), true, nil
		case "password":
			return derefString(item.Login.Password), true, nil
		case "totp":
			return derefString(item.Login.TOTP), true, nil
		default: // uri
			if len(item.Login.URIs) == 0 {
				return "", true, nil
			}
			return item.Login.URIs[0].URI, true, nil
		}
	case "private_key", "public_key", "fingerprint":
		if item.SSHKey == nil {
			return "", false, nil
		}
		switch field {
		case "private_key":
			return derefString(item.SSHKey.PrivateKey), true, nil
		case "public_key":
			return derefString(item.SSHKey.PublicKey), true, nil
		default:
			return derefString(item.SSHKey.KeyFingerprint), true, nil
		}
	}
	matches := make([]bwField, 0, 1)
	for _, custom := range item.Fields {
		if custom.Name == field {
			matches = append(matches, custom)
		}
	}
	switch len(matches) {
	case 0:
		return "", false, nil
	case 1:
		custom := matches[0]
		if custom.Type == 3 && custom.LinkedID != nil {
			if linked, ok := bwLinkedValue(item, *custom.LinkedID); ok {
				return linked, true, nil
			}
			if custom.Value != nil {
				return *custom.Value, true, nil
			}
			message := fmt.Sprintf("linked field %q targets an unsupported or absent linkedId", field)
			return "", false, &Error{State: StateUnreadable, Reason: message, Message: "vaultwarden: " + message, Err: ErrUnreadable}
		}
		return derefString(custom.Value), true, nil
	default:
		message := fmt.Sprintf("custom field name matches %d fields; use a unique field name", len(matches))
		return "", false, &Error{State: StateUnreadable, Reason: message, Message: "vaultwarden: " + message, Err: ErrUnreadable}
	}
}

func bwLinkedValue(item bwItem, linkedID int) (string, bool) {
	switch {
	case linkedID == 100 && item.Login != nil:
		return derefString(item.Login.Username), true
	case linkedID == 101 && item.Login != nil:
		return derefString(item.Login.Password), true
	case linkedID >= 300 && linkedID <= 305 && item.Card != nil:
		switch linkedID {
		case 300:
			return derefString(item.Card.CardholderName), true
		case 301:
			return derefString(item.Card.ExpMonth), true
		case 302:
			return derefString(item.Card.ExpYear), true
		case 303:
			return derefString(item.Card.Code), true
		case 304:
			return derefString(item.Card.Brand), true
		case 305:
			return derefString(item.Card.Number), true
		}
	case linkedID >= 400 && linkedID <= 418 && item.Identity != nil:
		identity := item.Identity
		switch linkedID {
		case 400:
			return derefString(identity.Title), true
		case 401:
			return derefString(identity.MiddleName), true
		case 402:
			return derefString(identity.Address1), true
		case 403:
			return derefString(identity.Address2), true
		case 404:
			return derefString(identity.Address3), true
		case 405:
			return derefString(identity.City), true
		case 406:
			return derefString(identity.State), true
		case 407:
			return derefString(identity.PostalCode), true
		case 408:
			return derefString(identity.Country), true
		case 409:
			return derefString(identity.Company), true
		case 410:
			return derefString(identity.Email), true
		case 411:
			return derefString(identity.Phone), true
		case 412:
			return derefString(identity.SSN), true
		case 413:
			return derefString(identity.Username), true
		case 414:
			return derefString(identity.PassportNumber), true
		case 415:
			return derefString(identity.LicenseNumber), true
		case 416:
			return derefString(identity.FirstName), true
		case 417:
			return derefString(identity.LastName), true
		case 418:
			if identity.FullName != nil {
				return *identity.FullName, true
			}
			var parts []string
			for _, part := range []*string{identity.Title, identity.FirstName, identity.MiddleName, identity.LastName} {
				if value := derefString(part); value != "" {
					parts = append(parts, value)
				}
			}
			return strings.Join(parts, " "), true
		}
	}
	return "", false
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func runBW(path string, args ...string) ([]byte, *Error) {
	cmd := exec.Command(path, append([]string{"--nointeraction"}, args...)...)
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			message := fmt.Sprintf("cannot run `bw`: %v", err)
			return nil, &Error{State: StateUnreadable, Reason: message, Message: message, Global: true, Err: ErrUnavailable}
		}
		return nil, classifyBWError(stderr.String(), exit)
	}
	return stdout.Bytes(), nil
}

// bwErrorLine picks the first stderr line that is not a Node warning or a bw config notice; it never uses stdout.
func bwErrorLine(stderr string, exit *exec.ExitError) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "(node:") || strings.HasPrefix(line, "(Use `bw ") ||
			strings.HasPrefix(line, "Warning:") || strings.HasPrefix(line, "Could not find dir") || strings.HasPrefix(line, "Could not find data file") {
			continue
		}
		line = strings.TrimPrefix(line, "Error: ")
		line = strings.TrimPrefix(line, "error: ")
		return line
	}
	return exit.Error()
}

func classifyBWError(stderr string, exit *exec.ExitError) *Error {
	lower := strings.ToLower(stderr)
	fail := func(state, reason string, global bool, cause error) *Error {
		return &Error{State: state, Reason: reason, Message: "vaultwarden: " + reason, Global: global, Err: cause}
	}
	switch {
	case strings.Contains(lower, "you are not logged in") || strings.Contains(lower, "not logged in"):
		return fail(StateUnreadable, "not logged in (run `bw login` and unlock it)", true, ErrUnavailable)
	case strings.Contains(lower, "vault is locked") || strings.Contains(lower, "session key is invalid") || strings.Contains(lower, "invalid session") || strings.Contains(lower, "session expired"):
		return fail(StateUnreadable, "vault is locked or the session expired (unlock with `bw unlock` and set BW_SESSION)", true, ErrUnavailable)
	case strings.Contains(lower, "unable to fetch serverconfig") || strings.Contains(lower, "fetch failed") || strings.Contains(lower, "econnrefused") ||
		strings.Contains(lower, "eai_again") || strings.Contains(lower, "enotfound") || strings.Contains(lower, "etimedout") ||
		strings.Contains(lower, "network") || strings.Contains(lower, "getaddrinfo") || strings.Contains(lower, "request to https://") && strings.Contains(lower, "failed"):
		return fail(StateUnreadable, "cannot reach the Bitwarden server", true, ErrUnavailable)
	case strings.Contains(lower, "re-prompt") || strings.Contains(lower, "reprompt") || (strings.Contains(lower, "master password") && strings.Contains(lower, "required")):
		return fail(StateUnreadable, "item requires master password re-prompt, which egzo does not support", false, ErrDenied)
	case strings.Contains(lower, "access denied") || strings.Contains(lower, "forbidden"):
		return fail(StateUnreadable, "access denied by the Bitwarden server", false, ErrDenied)
	case strings.Contains(lower, "not found"):
		return fail(StateMissing, "not found in the local vault cache; run `bw sync` if it is on the server", false, ErrNotFound)
	}
	line := bwErrorLine(stderr, exit)
	return fail(StateUnreadable, line, false, ErrUnreadable)
}

package config

import (
	"reflect"
	"testing"
)

func TestEgressWildcardServices(t *testing.T) {
	t.Run("a wildcard service without a secret is accepted and normalized", func(t *testing.T) {
		resolved, _ := mustResolve(t, t.TempDir(), "egress:\n  default:\n    services:\n      docs: { hosts: ['*.Example.COM.', 'Docs.example.org'], inspect: true }\n      all: { hosts: ['*'] }\n")
		services := resolved.Egress["default"].Services
		if want := []string{"*.example.com", "docs.example.org"}; !reflect.DeepEqual(services["docs"].Hosts, want) || !services["docs"].Inspect {
			t.Errorf("docs = %+v, want hosts %v", services["docs"], want)
		}
		if !reflect.DeepEqual(services["all"].Hosts, []string{"*"}) {
			t.Errorf("all = %+v", services["all"])
		}
	})

	t.Run("a wildcard service next to an exact injecting one is accepted", func(t *testing.T) {
		mustResolve(t, t.TempDir(), `
egress:
  default:
    services:
      browse: { hosts: ['*'], inspect: true }
      anthropic: env/KEY
`)
	})

	t.Run("a wildcard service defined by a child is refused when it holds a secret", func(t *testing.T) {
		wantProblems(t, t.TempDir(), `
egress:
  default: {}
  child:
    extends: default
    services:
      deploy-api: { hosts: ['*.example.com'], placeholder: VAR_1, headers: [H], credential: env/KEY }
`, `service "deploy-api"`, "exact", `"*.example.com"`)
	})

	t.Run("a child replacing a service with a wildcard secret one is refused", func(t *testing.T) {
		wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      svc: { hosts: [a.com], placeholder: VAR_2, headers: [H], credential: env/KEY }
  child:
    extends: default
    services:
      svc: { hosts: ['*'], placeholder: VAR_3, headers: [H], credential: env/KEY }
`, `service "svc"`, "exact")
	})

	t.Run("a secret cannot be bound to an inherited wildcard service", func(t *testing.T) {
		wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      browse: { hosts: ['*'], inspect: true }
  child:
    extends: default
    services:
      browse: { credential: env/KEY }
`, `service "browse"`, "placeholder")
	})

	t.Run("two services still cannot share an exact host with different injection", func(t *testing.T) {
		wantProblems(t, t.TempDir(), `
egress:
  default:
    services:
      a: { hosts: [x.com], placeholder: VAR_4, headers: [A], credential: env/KEY }
      b: { hosts: [x.com], placeholder: VAR_5, headers: [B], credential: env/KEY }
`, "both cover host")
	})
}

// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package hub

import (
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/stack"
)

// The job approval view reads the project's spec snapshot; a real resolved project must decode into the part it reads.
func TestTheJobSpecReaderReadsAResolvedStockSnapshot(t *testing.T) {
	project := &config.Resolved{
		Name: "web",
		Jobs: map[string]config.ResolvedJob{
			"prod-deploy": {
				Image: "alpine:3", Timeout: "10m", Egress: "prod", Runtime: &config.Runtime{Name: "kata"},
				Secrets:  map[string]string{"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"},
				Services: map[string]string{"db": "the production database"},
			},
		},
		Egress: map[string]*config.ResolvedProfile{
			"prod": {
				Allow: []string{"db.example.com"},
				Services: map[string]*config.ResolvedService{
					"github": {Hosts: []string{"github.com", "api.github.com"}, Credential: &config.Credential{Method: config.MethodSecret, Secret: "main/github/token"}},
				},
				SSH: map[string]*config.ResolvedSSH{
					"prod": {Host: "prod.example.com", Port: 22, User: "deploy", Key: "main/PROD_SSH_KEY", HostKey: "SHA256:Fp3xAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
				},
			},
		},
	}
	data, err := yaml.Marshal(stack.Snapshot{CreatedBy: "egzo/test", SpecVersion: "1", ConfigHashes: map[string]string{}, Config: project})
	if err != nil {
		t.Fatalf("marshal a resolved snapshot: %v", err)
	}
	var snap jobSpecSnapshot
	if err := yaml.Unmarshal(data, &snap); err != nil {
		t.Fatalf("read the resolved snapshot: %v\n%s", err, data)
	}
	job := snap.Config.Jobs["prod-deploy"]
	if job.Secrets["env/DEPLOY_KEY"] != "SSH private key for deploy@prod, PEM" || job.Services["db"] != "the production database" {
		t.Errorf("job = %+v", job)
	}
	profile := snap.Config.Egress["prod"]
	if profile == nil || len(profile.Allow) != 1 || profile.Allow[0] != "db.example.com" || profile.Services["github"] == nil ||
		profile.Services["github"].Credential == nil || profile.Services["github"].Credential.Secret != "main/github/token" ||
		profile.SSH["prod"] == nil || profile.SSH["prod"].Host != "prod.example.com" || profile.SSH["prod"].Port != 22 {
		t.Errorf("egress profile = %+v", profile)
	}
}

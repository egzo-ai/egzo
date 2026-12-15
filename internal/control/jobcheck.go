// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/names"
)

// checkJobBundle checks the bundle's paths and sizes, and returns it as it is kept.
func checkJobBundle(files map[string]string) (map[string]string, error) {
	if len(files) == 0 {
		return nil, badRequest("a job needs a bundle: at least one file, with its contents")
	}
	if len(files) > hublink.MaxJobFiles {
		return nil, badRequest("a job bundle is at most %d files: this one has %d", hublink.MaxJobFiles, len(files))
	}
	out := make(map[string]string, len(files))
	total := 0
	for path, content := range files {
		if why := names.BundlePath(path); why != "" {
			return nil, badRequest("the bundle's file %q is not a path: %s", path, why)
		}
		if len(content) > hublink.MaxJobFileBytes {
			return nil, badRequest("the bundle's file %q is %d bytes, over the limit of %d KB per file", path, len(content), hublink.MaxJobFileBytes>>10)
		}
		if !utf8.ValidString(content) {
			return nil, badRequest("the bundle's file %q is not text: a bundle's files are UTF-8 text", path)
		}
		total += len(content)
		out[path] = content
	}
	if total > hublink.MaxJobBundleBytes {
		return nil, badRequest("the job bundle is %d bytes, over the limit of %d KB", total, hublink.MaxJobBundleBytes>>10)
	}
	return out, nil
}

// checkJobCommand checks the main command. Its first argument is the bundle file that runs, named by a relative path, and egzo
// executes it directly: its shebang picks the interpreter. The other arguments are free-form, shown to the approver and covered by
// the hash. `sh -c "..."` is refused because its first argument is not a bundle file, which keeps what a person reviews in files.
func checkJobCommand(command []string, files map[string]string) error {
	if len(command) == 0 {
		return badRequest("a job needs a main command: the argv to run, such as [\"./deploy.sh\"]")
	}
	if len(command) > hublink.MaxJobCommandArgs {
		return badRequest("the main command has %d arguments, over the limit of %d", len(command), hublink.MaxJobCommandArgs)
	}
	for i, arg := range command {
		if arg == "" {
			return badRequest("argument %d of the main command is empty", i+1)
		}
		if len(arg) > hublink.MaxJobArgBytes {
			return badRequest("argument %d of the main command is over %d KB", i+1, hublink.MaxJobArgBytes>>10)
		}
		if strings.ContainsAny(arg, "\x00\n\r") {
			return badRequest("argument %d of the main command holds a NUL or a line break: put a script in the bundle, and run its file", i+1)
		}
	}
	first := command[0]
	if strings.HasPrefix(first, "-") || strings.HasPrefix(first, "/") {
		return badRequest("the main command is the bundle's file to run, as a relative path such as ./run.sh, not %q: put the "+
			"interpreter in that file's shebang, as in #!/bin/sh", first)
	}
	main := strings.TrimPrefix(first, "./")
	if why := names.BundlePath(main); why != "" {
		return badRequest("the main command names %q, which is not a path inside the bundle: %s", first, why)
	}
	if _, ok := files[main]; !ok {
		return badRequest("the main command runs %q, which is not a file of the bundle: its first argument is the file egzo runs "+
			"directly, and the interpreter belongs in that file's shebang, as in #!/bin/sh", first)
	}
	return nil
}

// checkJobAllowlist checks that every name a request asks for is one its job template allows, each once, and returns them sorted.
func checkJobAllowlist(requested []string, allowed map[string]string, what string) ([]string, error) {
	if len(requested) > hublink.MaxJobAllowList {
		return nil, badRequest("a request names at most %d %ss", hublink.MaxJobAllowList, what)
	}
	out := []string{}
	for _, name := range requested {
		if _, ok := allowed[name]; !ok {
			names := make([]string, 0, len(allowed))
			for name := range allowed {
				names = append(names, name)
			}
			sort.Strings(names)
			if len(names) == 0 {
				return nil, badRequest("the job template allows no %s, so a request cannot name %q", what, name)
			}
			return nil, badRequest("%q is not a %s the job template allows: it allows %s", name, what, strings.Join(names, ", "))
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// jobHashInput is the canonical encoding one approval covers: sha256 over this as JSON, with the map's keys sorted by
// encoding/json, no whitespace, and the secret references and service names sorted. An edited or replayed request changes it.
type jobHashInput struct {
	Template  string            `json:"template"`
	Image     string            `json:"image"` // the repository at the resolved digest
	Egress    string            `json:"egress"`
	Timeout   string            `json:"timeout"`
	Resources config.Resources  `json:"resources"`
	Runtime   string            `json:"runtime"`
	Command   []string          `json:"command"`
	Files     map[string]string `json:"files"`
	Secrets   []string          `json:"secrets"`
	Services  []string          `json:"services"`
}

func jobHash(record *jobRecord) string {
	secrets, services := append([]string{}, record.Secrets...), append([]string{}, record.Services...)
	sort.Strings(secrets)
	sort.Strings(services)
	data, err := json.Marshal(jobHashInput{Template: record.Template, Image: record.Reference, Egress: record.Egress, Timeout: record.Timeout,
		Resources: record.Resources, Runtime: record.Runtime, Command: record.Command, Files: record.Files, Secrets: secrets, Services: services})
	if err != nil { // only strings, slices and maps of strings: nothing here can fail
		panic("job hash: " + err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

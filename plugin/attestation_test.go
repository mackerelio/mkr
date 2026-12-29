package plugin

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
)

func TestReleaseIdentity(t *testing.T) {
	id, err := releaseIdentity(&installTarget{owner: "org", repo: "plugin", releaseTag: "v1.0"})
	if err != nil {
		t.Fatal(err)
	}
	const repo = "https://github.com/org/plugin"
	const ref = "refs/heads/master"
	const workflow = repo + "/.github/workflows/release.yml@"
	cert := certificate.Summary{SubjectAlternativeName: workflow + ref}
	cert.Issuer = "https://token.actions.githubusercontent.com"
	cert.SourceRepositoryOwnerURI = "https://github.com/org"
	cert.SourceRepositoryURI = repo
	cert.SourceRepositoryRef = ref
	if err := id.Verify(cert); err != nil {
		t.Fatal(err)
	}
	tagged := cert
	tagged.SourceRepositoryRef = "refs/tags/v1.0"
	tagged.SubjectAlternativeName = workflow + tagged.SourceRepositoryRef
	if err := id.Verify(tagged); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*certificate.Summary){
		"issuer":     func(c *certificate.Summary) { c.Issuer = "https://example.org" },
		"repository": func(c *certificate.Summary) { c.SourceRepositoryURI = repo + "-other" },
		"owner":      func(c *certificate.Summary) { c.SourceRepositoryOwnerURI = "https://github.com/other" },
		"workflow": func(c *certificate.Summary) {
			c.SubjectAlternativeName = repo + "-other/.github/workflows/release.yml@" + ref
		},
	} {
		other := cert
		change(&other)
		if id.Verify(other) == nil {
			t.Errorf("accepted wrong %s", name)
		}
	}
}

func TestCheckBundleFile(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		ok         bool
	}{
		{"json", "{\n  \"valid\": true\n}", true},
		{"jsonl", "{}\n{\"valid\":true}\n", true},
		{"empty", "", false},
		{"unmatched", "{}\n{}", false},
		{"malformed", "{\"valid\":true}\n{", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bundle")
			if err := os.WriteFile(path, []byte(tt.body), 0600); err != nil {
				t.Fatal(err)
			}
			err := checkBundleFile(path, func(raw json.RawMessage) error {
				var b struct{ Valid bool }
				if json.Unmarshal(raw, &b) != nil || !b.Valid {
					return errors.New("invalid")
				}
				return nil
			})
			if (err == nil) != tt.ok {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}

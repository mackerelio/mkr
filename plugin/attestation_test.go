package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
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

func TestAttestationTarget(t *testing.T) {
	const asset = "/releases/download/v1.0/plugin_linux_arm64.zip"
	const original = "https://github.com/old/plugin" + asset
	const moved = "https://github.com/new/plugin" + asset
	const cdn = "https://storage.example.org/file"
	for _, tt := range []struct {
		name      string
		status    int
		redirects []string
		want      string
	}{
		{"no transfer", 302, []string{cdn}, "old/plugin"},
		{"transfer", 301, []string{moved, cdn}, "new/plugin"},
		{"multiple moves", 308, []string{moved, "https://github.com/final/renamed" + asset, cdn}, "final/renamed"},
		{"external bounce", 301, []string{cdn, moved}, "old/plugin"},
		{"temporary", 302, []string{moved}, "old/plugin"},
		{"different asset", 301, []string{moved + ".other"}, "old/plugin"},
		{"different tag", 301, []string{"https://github.com/new/plugin/releases/download/v2/plugin_linux_arm64.zip"}, "old/plugin"},
		{"http", 301, []string{"http://github.com/new/plugin" + asset}, "old/plugin"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, original, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, location := range tt.redirects {
				next, err := http.NewRequest(http.MethodGet, location, nil)
				if err != nil {
					t.Fatal(err)
				}
				next.Response = &http.Response{StatusCode: tt.status, Request: req}
				req = next
			}
			got := attestationTarget(installTarget{owner: "old", repo: "plugin"}, req)
			if got.owner+"/"+got.repo != tt.want {
				t.Fatalf("got %s/%s, want %s", got.owner, got.repo, tt.want)
			}
		})
	}
}

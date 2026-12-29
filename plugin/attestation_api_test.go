package plugin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/klauspost/compress/snappy"
)

type attestationTransport func(*http.Request) (*http.Response, error)

func (f attestationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckAttestations(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		ok     bool
	}{
		{"missing", 200, `{"attestations":[]}`, false},
		{"forbidden", 403, `{}`, false},
		{"malformed", 200, `{`, false},
		{"invalid", 200, `{"attestations":[{"bundle":1}]}`, false},
		{"second matches", 200, `{"attestations":[{"bundle":1},{"bundle":2}]}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &http.Client{Transport: attestationTransport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
					t.Error("missing GitHub API version")
				}
				if r.URL.Path != "/repos/org/plugin/attestations/sha256:01ff" || r.Header.Get("Authorization") != "Bearer test" {
					t.Errorf("unexpected request %s", r.URL)
				}
				return &http.Response{StatusCode: tt.status, Status: http.StatusText(tt.status), Body: io.NopCloser(strings.NewReader(tt.body))}, nil
			})}
			err := checkAttestations(t.Context(), client, "https://api.github.com", "org", "plugin", "test", []byte{1, 255}, func(b json.RawMessage) error {
				if string(b) == "2" {
					return nil
				}
				return errors.New("invalid")
			})
			if (err == nil) != tt.ok {
				t.Fatalf("unexpected verification result: %v", err)
			}
		})
	}
}

func TestBundleDownload(t *testing.T) {
	for _, mediaType := range []string{"application/json", "application/x-snappy; charset=binary"} {
		t.Run(mediaType, func(t *testing.T) {
			client := &http.Client{Transport: attestationTransport(func(r *http.Request) (*http.Response, error) {
				header := make(http.Header)
				body := `{"attestations":[{"bundle_url":"https://storage.example.org/bundle"}]}`
				if r.URL.Host == "storage.example.org" {
					if r.Header.Get("Authorization") != "" {
						t.Fatal("forwarded GitHub token")
					}
					body = `{"signed":true}`
					header.Set("Content-Type", mediaType)
					if mediaType != "application/json" {
						body = string(snappy.Encode(nil, []byte(body)))
					}
				}
				return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			err := checkAttestations(t.Context(), client, "https://api.github.com", "org", "repo", "secret", []byte{1}, func(raw json.RawMessage) error {
				if string(raw) != `{"signed":true}` {
					return errors.New("wrong bundle")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

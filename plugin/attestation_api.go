package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
)

var nextAttestationPage = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// A release may also have SBOMs or attestations from other workflows.
func checkAttestations(ctx context.Context, client *http.Client, base, owner, repo, token string, digest []byte, check func(json.RawMessage) error) error {
	var lastErr error

	endpoint := fmt.Sprintf("%s/repos/%s/%s/attestations/sha256:%x?per_page=100", base, url.PathEscape(owner), url.PathEscape(repo), digest)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return fmt.Errorf("GitHub attestations API: %s", resp.Status)
		}
		var result struct {
			Attestations []struct {
				BundleURL string          `json:"bundle_url"`
				Bundle    json.RawMessage `json:"bundle"`
			} `json:"attestations"`
		}
		err = json.NewDecoder(resp.Body).Decode(&result)
		resp.Body.Close()
		if err != nil {
			return err
		}
		for _, a := range result.Attestations {
			if a.BundleURL != "" && len(a.Bundle) == 0 {
				a.Bundle, lastErr = downloadBundle(ctx, client, a.BundleURL)
				if lastErr != nil {
					continue
				}
			}
			if lastErr = check(a.Bundle); lastErr == nil {
				return nil
			}
		}
		next := nextAttestationPage.FindStringSubmatch(resp.Header.Get("Link"))
		if next == nil {
			break
		}
		u, err := url.Parse(next[1])
		if err != nil || u.Scheme != req.URL.Scheme || u.Host != req.URL.Host || u.Path != req.URL.Path || u.String() == endpoint {
			return errors.New("invalid GitHub attestations pagination link")
		}
		endpoint = u.String()
	}
	if lastErr == nil {
		return errors.New("no GitHub attestations found")
	}
	return fmt.Errorf("no matching build provenance: %w", lastErr)
}

// Signed download URLs may point outside GitHub. Never forward the API token.
func downloadBundle(ctx context.Context, client *http.Client, location string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Host == "" || req.URL.User != nil {
		return nil, errors.New("invalid GitHub bundle URL")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("failed to download GitHub bundle")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub bundle download: %s", resp.Status)
	}
	const maxSize = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSize {
		return nil, errors.New("GitHub bundle exceeds 16 MiB")
	}
	return raw, nil
}

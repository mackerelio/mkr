package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/klauspost/compress/snappy"
	"github.com/mackerelio/mkr/logger"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

var githubReleaseAsset = regexp.MustCompile(`^/([a-zA-Z0-9_-]+)/([a-zA-Z0-9_.-]+)/(releases/download/[^/]+/[^/]+)$`)

// Only follow repository moves on GitHub itself. Stop at the first asset CDN
// redirect so a storage host cannot choose the expected signing identity.
func attestationTarget(target installTarget, req *http.Request) installTarget {
	var chain []*http.Request
	for req != nil {
		chain = append(chain, req)
		if req.Response == nil {
			break
		}
		req = req.Response.Request
	}
	slices.Reverse(chain)
	var asset string
	for i, r := range chain {
		u := r.URL
		if u.Scheme != "https" || u.Host != "github.com" || u.User != nil {
			break
		}
		parts := githubReleaseAsset.FindStringSubmatch(u.EscapedPath())
		if parts == nil {
			break
		}
		if i == 0 {
			asset = parts[3]
			continue
		}
		if parts[3] != asset || (r.Response.StatusCode != http.StatusMovedPermanently && r.Response.StatusCode != http.StatusPermanentRedirect) {
			break
		}
		target.owner, target.repo = parts[1], parts[2]
	}
	return target
}

func releaseIdentity(it *installTarget) (verify.CertificateIdentity, error) {
	owner := "https://github.com/" + it.owner
	repo := owner + "/" + it.repo
	// Match gh attestation verify --repo. Release workflows may run on a branch.
	san := "(?i)^" + regexp.QuoteMeta(repo) + "/"
	id, err := verify.NewShortCertificateIdentity("https://token.actions.githubusercontent.com", "", "", san)
	if err != nil {
		return id, err
	}
	id.SourceRepositoryURI = repo
	id.SourceRepositoryOwnerURI = owner
	return id, nil
}

func verifyPluginAttestation(ctx context.Context, file string, it *installTarget, bundlePath string) error {
	source := "GitHub API"
	if bundlePath != "" {
		source = fmt.Sprintf("bundle %q", bundlePath)
	}
	repo := it.owner + "/" + it.repo
	logger.Log("", fmt.Sprintf("Verifying attestation for %s using %s", repo, source))
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return err
	}
	digest := h.Sum(nil)
	id, err := releaseIdentity(it)
	if err != nil {
		return err
	}
	trusted, err := root.FetchTrustedRoot()
	if err != nil {
		return fmt.Errorf("fetch Sigstore trusted root: %w", err)
	}
	v, err := verify.NewVerifier(trusted, verify.WithSignedCertificateTimestamps(1), verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		return err
	}
	policy := verify.NewPolicy(verify.WithArtifactDigest("sha256", digest), verify.WithCertificateIdentity(id))
	check := func(raw json.RawMessage) error {
		var b bundle.Bundle
		if err := b.UnmarshalJSON(raw); err != nil {
			return fmt.Errorf("decode Sigstore bundle: %w", err)
		}
		result, err := v.Verify(&b, policy)
		if err != nil {
			return err
		}
		if result.Statement == nil || result.Statement.GetPredicateType() != "https://slsa.dev/provenance/v1" {
			return fmt.Errorf("expected SLSA build provenance v1")
		}
		return nil
	}
	if bundlePath != "" {
		err = checkBundleFile(bundlePath, check)
	} else {
		client := &http.Client{Timeout: 30 * time.Second}
		err = checkAttestations(ctx, client, defaultAPIGithubURL, it.owner, it.repo, getGithubToken(), digest, check)
	}
	if err != nil {
		return err
	}
	logger.Log("", fmt.Sprintf("Verified build provenance for %s (sha256:%x)", repo, digest))
	return nil
}

const maxBundleSize = 16 << 20

// GitHub serves raw Snappy blocks, not framed streams. Check the decoded
// length before Decode allocates its output buffer.
func readBundle(r io.Reader, compressed bool) (json.RawMessage, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBundleSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBundleSize {
		return nil, fmt.Errorf("attestation bundle exceeds 16 MiB")
	}
	if !compressed {
		return raw, nil
	}
	size, err := snappy.DecodedLen(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid Snappy bundle: %w", err)
	}
	if size > maxBundleSize {
		return nil, fmt.Errorf("decoded Snappy bundle exceeds 16 MiB")
	}
	decoded, err := snappy.Decode(nil, raw)
	if err != nil {
		return nil, fmt.Errorf("decode Snappy bundle: %w", err)
	}
	return decoded, nil
}

// Accept GitHub's Snappy downloads, JSON, or gh's JSONL output.
// A file can contain unrelated attestations alongside valid provenance.
func checkBundleFile(path string, check func(json.RawMessage) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Raw Snappy has no magic number. Keep JSONL streaming and only retry
	// as Snappy if the first JSON value cannot be parsed.
	dec := json.NewDecoder(f)
	trySnappy := true
	var lastErr error
	matched := false
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if err == io.EOF {
			break
		}
		if err != nil && trySnappy {
			if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
				return seekErr
			}
			decoded, decodeErr := readBundle(f, true)
			if decodeErr != nil {
				return fmt.Errorf("decode attestation bundle %q: JSON: %v; %w", path, err, decodeErr)
			}
			dec = json.NewDecoder(bytes.NewReader(decoded))
			err = dec.Decode(&raw)
		}
		trySnappy = false
		if err != nil {
			return fmt.Errorf("decode attestation bundle %q: %w", path, err)
		}
		if !matched {
			lastErr = check(raw)
			matched = lastErr == nil
		}
	}
	if matched {
		return nil
	}
	if lastErr == nil {
		return fmt.Errorf("empty attestation bundle %q", path)
	}
	return fmt.Errorf("no matching build provenance in %q: %w", path, lastErr)
}

package main

// White-box testing required: the source updater's review decision
// and the score type it reads are private to this command.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-ydb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-ydb-plugin/internal/vulnerability"
)

func testSnapshot(t *testing.T, source []byte, now time.Time) (string, snapshot) {
	t.Helper()
	var current snapshot
	if err := json.Unmarshal(vulnerability.Snapshot(), &current); err != nil {
		t.Fatal(err)
	}
	content, err := advisoryContent(source)
	if err != nil {
		t.Fatal(err)
	}
	rawDigest, contentDigest := sha256.Sum256(source), sha256.Sum256(content)
	current.SourceSHA256 = hex.EncodeToString(rawDigest[:])
	current.AdvisoryContentSHA256 = hex.EncodeToString(contentDigest[:])
	current.RetrievedAt = now
	path := filepath.Join(t.TempDir(), "ydb.json")
	if err := writeJSON(path, current); err != nil {
		t.Fatal(err)
	}
	return path, current
}

func TestDocumentationRevisionDoesNotCreateReview(t *testing.T) {
	c := testcheck.New(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	before := []byte("---\nrevision: first\n---\n# Security changelog\nCVE-2026-10549\n")
	after := []byte("---\nrevision: second\n---\n# Security changelog\nCVE-2026-10549\n")
	path, current := testSnapshot(t, before, now)
	c.Assert(update(path, after, now.Add(time.Hour)), qt.IsNil)
	data, err := os.ReadFile(path)
	c.Assert(err, qt.IsNil)
	var retained snapshot
	c.Assert(json.Unmarshal(data, &retained), qt.IsNil)
	c.Assert(retained.SourceSHA256, qt.Equals, current.SourceSHA256)
	c.Assert(retained.RetrievedAt, qt.Equals, current.RetrievedAt)
	c.Assert(update(path, after, now.Add(refreshInterval)), qt.IsNil)
	data, err = os.ReadFile(path)
	c.Assert(err, qt.IsNil)
	c.Assert(json.Unmarshal(data, &retained), qt.IsNil)
	digest := sha256.Sum256(after)
	c.Assert(retained.SourceSHA256, qt.Equals, hex.EncodeToString(digest[:]))
	c.Assert(retained.RetrievedAt, qt.Equals, now.Add(refreshInterval))
	_, err = os.Stat(filepath.Join(filepath.Dir(path), "review", "ydb.json"))
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
}

func TestChangedAdvisoryContentNeedsReview(t *testing.T) {
	c := testcheck.New(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	before := []byte("---\nrevision: first\n---\n# Security changelog\nCVE-2026-10549\nCVE-2022-28228\nCVE-2023-45825\n")
	changed := []byte("---\nrevision: second\n---\n# Security changelog\nCVE-2026-10549\nCVE-2023-45825\nCVE-2027-12345\nCVE-2027-12345\n")
	path, current := testSnapshot(t, before, now)
	c.Assert(update(path, changed, now.Add(time.Hour)), qt.IsNil)
	reviewPath := filepath.Join(filepath.Dir(path), "review", "ydb.json")
	data, err := os.ReadFile(reviewPath)
	c.Assert(err, qt.IsNil)
	var pending review
	c.Assert(json.Unmarshal(data, &pending), qt.IsNil)
	c.Assert(pending.AddedIDs, qt.DeepEquals, []string{"CVE-2027-12345"})
	c.Assert(pending.MissingIDs, qt.DeepEquals, []string{"CVE-2022-28228"})
	c.Assert(pending.ReviewedSHA, qt.Equals, current.SourceSHA256)
	c.Assert(update(path, changed, now.Add(2*time.Hour)), qt.IsNil)
	again, err := os.ReadFile(reviewPath)
	c.Assert(err, qt.IsNil)
	c.Assert(again, qt.DeepEquals, data)
	c.Assert(update(path, before, now.Add(3*time.Hour)), qt.IsNil)
	_, err = os.Stat(reviewPath)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
}

func TestChangedSourceWithoutAdvisoriesIsRefused(t *testing.T) {
	c := testcheck.New(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	before := []byte("---\nrevision: first\n---\n# Security changelog\nCVE-2026-10549\n")
	path, _ := testSnapshot(t, before, now)
	c.Assert(update(path, []byte("---\nrevision: second\n---\n# Security changelog\nNo advisory records\n"), now), qt.ErrorMatches, "changed source contains no CVE IDs")
	c.Assert(update(path, []byte("missing heading"), now), qt.ErrorMatches, "YDB security changelog heading missing")
}

// reviewedAdvisory is a reviewed snapshot with one advisory whose cvss field
// is written as the given JSON value.
func reviewedAdvisory(cvss string) []byte {
	return []byte(`{"schema_version":2,"product":"ydb","source":"` + sourceURL + `","retrieved_at":"2026-11-11T12:00:00Z",` +
		`"source_sha256":"a","advisory_content_sha256":"b","coverage":"complete",` +
		`"advisories":[{"id":"CVE-2026-10549","component":"server","description":"d","url":"u","cvss":` + cvss + `,"ranges":[]}]}`)
}

// TestScore_HappyPath reads a reviewed score and writes it back as a string
// with one digit after the point, as the host reads it.
func TestScore_HappyPath(t *testing.T) {
	for _, tc := range []struct {
		name, cvss, want string
	}{
		{name: "one digit after the point", cvss: `"9.8"`, want: `"cvss": "9.8"`},
		{name: "a zero tenth", cvss: `"8.0"`, want: `"cvss": "8.0"`},
		{name: "no point", cvss: `"8"`, want: `"cvss": "8.0"`},
		{name: "the highest score", cvss: `"10.0"`, want: `"cvss": "10.0"`},
		{name: "zero", cvss: `"0.0"`, want: `"cvss": "0.0"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			var current snapshot
			c.Assert(json.Unmarshal(reviewedAdvisory(tc.cvss), &current), qt.IsNil)
			path := filepath.Join(t.TempDir(), "ydb.json")
			c.Assert(writeJSON(path, current), qt.IsNil)
			data, err := os.ReadFile(path)
			c.Assert(err, qt.IsNil)
			c.Assert(string(data), qt.Contains, tc.want)
		})
	}
}

// TestScore_ReadsNullAsNoScore keeps an advisory without a score without one.
func TestScore_ReadsNullAsNoScore(t *testing.T) {
	c := testcheck.New(t)
	var current snapshot
	c.Assert(json.Unmarshal(reviewedAdvisory(`null`), &current), qt.IsNil)
	c.Assert(current.Advisories[0].CVSS, qt.IsNil)
	data, err := json.Marshal(current)
	c.Assert(err, qt.IsNil)
	c.Assert(string(data), qt.Not(qt.Contains), `"cvss"`)
}

// TestScore_FailurePath refuses a JSON number and a string outside the
// grammar, so neither is rounded or written back in a form the host refuses.
// The grammar is stricter than the host's on purpose: the tool reads only its
// own reviewed file, so it refuses a space or a leading zero rather than
// normalizing it.
func TestScore_FailurePath(t *testing.T) {
	for _, tc := range []struct {
		name, cvss, want string
	}{
		{name: "a JSON number", cvss: `9.8`, want: `.*cvss 9\.8 is not a JSON string.*`},
		{name: "a whole JSON number", cvss: `8`, want: `.*cvss 8 is not a JSON string.*`},
		{name: "two digits after the point", cvss: `"8.85"`, want: `.*cvss "8\.85" is not a score.*`},
		{name: "above ten", cvss: `"10.1"`, want: `.*cvss "10\.1" is not a score.*`},
		{name: "a sign", cvss: `"-1.0"`, want: `.*cvss "-1\.0" is not a score.*`},
		{name: "an exponent", cvss: `"9e0"`, want: `.*cvss "9e0" is not a score.*`},
		{name: "an empty string", cvss: `""`, want: `.*cvss "" is not a score.*`},
		{name: "surrounding space", cvss: `" 8.0"`, want: `.*cvss " 8\.0" is not a score.*`},
		{name: "a leading zero", cvss: `"08"`, want: `.*cvss "08" is not a score.*`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testcheck.New(t)
			var current snapshot
			c.Assert(json.Unmarshal(reviewedAdvisory(tc.cvss), &current), qt.ErrorMatches, tc.want)
		})
	}
}

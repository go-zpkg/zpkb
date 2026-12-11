package build

import (
	"errors"
	"testing"
)

// An offline run never reaches the network, and the `sha:` file lives there: it
// is not fetched. The recipe's own pin still binds.
func TestOfflineDoesNotFetchTheChecksumFile(t *testing.T) {
	calls := 0
	r := &Runner{Offline: true, FetchSHA: func(string, string) (string, error) {
		calls++
		return digestB, nil
	}}
	if err := r.verifyChecksum(source{url: "https://example.org/x.tgz", sha: "https://example.org/x.sha256"}, digestA); err != nil {
		t.Fatalf("an offline run was refused: %v", err)
	}
	if calls != 0 {
		t.Errorf("the checksum file was fetched %d time(s) offline", calls)
	}
	err := r.verifyChecksum(source{url: "u", sha256: digestA, sha: "https://example.org/x.sha256"}, digestB)
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Errorf("the recipe pin was skipped offline: %v", err)
	}
}

func TestOnlineStillFetchesTheChecksumFile(t *testing.T) {
	calls := 0
	r := &Runner{FetchSHA: func(string, string) (string, error) {
		calls++
		return digestB, nil
	}}
	err := r.verifyChecksum(source{url: "https://example.org/x.tgz", sha: "https://example.org/x.sha256"}, digestA)
	if !errors.Is(err, ErrChecksumMismatch) || calls != 1 {
		t.Errorf("calls=%d err=%v", calls, err)
	}
}

package server

import (
	"strings"
	"testing"
	"time"
)

func TestUploadURLs(t *testing.T) {
	t0 := time.Unix(1_000_000_000, 0)
	c := caller{name: "a", base: "https://vault.example.com/"}
	cases := []struct {
		name    string
		offered int           // URLs client a asks for at t0 before the checked one
		other   int           // URLs another client asks for at t0
		after   time.Duration // time between the offer and the upload
		wantErr string        // the checked offer must fail with this
		want    bool          // whether the upload is accepted
	}{
		{"an upload within the time limit is accepted", 0, 0, uploadTTL - time.Second, "", true},
		{"an upload after the time limit is refused", 0, 0, uploadTTL + time.Second, "", false},
		{"a client may hold 20 URLs at once", maxPendingUploads - 1, 0, 0, "", true},
		{"the 21st URL of one client is refused", maxPendingUploads, 0, 0, "already waiting", false},
		{"URLs of another client do not count", 0, maxPendingUploads, 0, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var u uploads
			for range tc.offered {
				if _, err := u.offer(c, "Inbox/x.png", "", t0); err != nil {
					t.Fatal(err)
				}
			}
			for range tc.other {
				if _, err := u.offer(caller{name: "b", base: c.base}, "Inbox/x.png", "", t0); err != nil {
					t.Fatal(err)
				}
			}
			text, err := u.offer(c, "Inbox/x.png", "", t0)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("offer error %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			_, id, ok := strings.Cut(text, "https://vault.example.com"+UploadPath)
			if !ok {
				t.Fatalf("no upload URL in %q", text)
			}
			id, _, _ = strings.Cut(id, "\n")
			up := u.take(id, t0.Add(tc.after))
			if got := up != nil; got != tc.want {
				t.Fatalf("upload accepted %v, want %v", got, tc.want)
			}
			if u.take(id, t0) != nil {
				t.Error("an upload URL worked twice")
			}
		})
	}
}

func TestUploadOverStdioIsRefused(t *testing.T) {
	var u uploads
	if _, err := u.offer(caller{name: "stdio"}, "Inbox/x.png", "", time.Now()); err == nil || !strings.Contains(err.Error(), "base64") {
		t.Errorf("offer without a base URL: error %v, want a pointer to base64", err)
	}
}

package server

import (
	"testing"
	"time"
)

func TestVolumeBuckets(t *testing.T) {
	t0 := time.Unix(1_000_000_000, 0)
	cases := []struct {
		name  string
		limit int           // files per hour
		spend int           // files created at t0
		after time.Duration // time until the next attempt
		want  bool          // whether the next file is allowed
	}{
		{"a client starts with its whole hour available", 2, 1, 0, true},
		{"spending the hour at once blocks the next file", 2, 2, 0, false},
		{"the bucket refills gradually: half an hour gives back one of two files", 2, 2, 30 * time.Minute, true},
		{"less than that gives back nothing whole", 2, 2, 29 * time.Minute, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var v volume
			b := v.limiter("a", c.limit, 0)
			for range c.spend {
				b.files.AllowN(t0, 1)
			}
			if got := v.limiter("a", c.limit, 0).files.TokensAt(t0.Add(c.after)) >= 1; got != c.want {
				t.Errorf("next file allowed %v, want %v", got, c.want)
			}
			if v.limiter("b", c.limit, 0).files.TokensAt(t0) < float64(c.limit) {
				t.Error("another client was charged")
			}
		})
	}
}

func TestVolumeLimitsFollowTheConfig(t *testing.T) {
	var v volume
	first := v.limiter("a", 2, 100)
	cases := []struct {
		name         string
		files        int
		bytes        int64
		sameBuckets  bool
		noFileBucket bool
	}{
		{"unchanged limits keep the client's buckets and what it spent", 2, 100, true, false},
		{"changed limits after a config reload start new buckets", 5, 100, false, false},
		{"a limit of 0 means no bucket at all", 0, 100, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := v.limiter("a", c.files, c.bytes)
			if (got == first) != c.sameBuckets {
				t.Errorf("same buckets %v, want %v", got == first, c.sameBuckets)
			}
			if (got.files == nil) != c.noFileBucket {
				t.Errorf("file bucket nil %v, want %v", got.files == nil, c.noFileBucket)
			}
		})
	}
}

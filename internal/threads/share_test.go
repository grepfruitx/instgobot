package threads

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fakeShare(t *testing.T, location string) *int {
	t.Helper()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if strings.Contains(r.UserAgent(), "Mozilla") || location == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	orig := shareBaseURL
	shareBaseURL = srv.URL + "/share/"
	t.Cleanup(func() { shareBaseURL = orig })
	return &hits
}

func TestResolveShareLink(t *testing.T) {
	fakeShare(t, "https://www.threads.com/@a.b/post/DhNx_A-e?xmt=token&slof=1")
	got, err := resolveShareLink(t.Context(), "https://www.threads.com/share/FRMsbGtUg?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://www.threads.com/@a.b/post/DhNx_A-e"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestResolveShareLinkLeavesPostLinksAlone(t *testing.T) {
	hits := fakeShare(t, "")
	const link = "https://www.threads.com/@a/post/ABC?xmt=1"
	got, err := resolveShareLink(t.Context(), link)
	if err != nil || got != link || *hits != 0 {
		t.Fatalf("got %q, err %v, hits %d", got, err, *hits)
	}
}

func TestResolveShareLinkWithoutPost(t *testing.T) {
	for _, location := range []string{"", "https://www.threads.com/login"} {
		fakeShare(t, location)
		if got, err := resolveShareLink(t.Context(), "https://www.threads.com/share/dead"); err == nil {
			t.Fatalf("location %q: expected an error, got %q", location, got)
		}
	}
}

func TestProcessShareLink(t *testing.T) {
	fakeShare(t, "https://www.threads.com/@a/post/ABC?xmt=1")
	newAPIServer(t, http.StatusOK, `{"success":true,"type":"text","postText":"hello","media":[]}`)
	st := newTestStore(t)
	b, sent := fakeTelegram(t)

	Process(t.Context(), b, st, 1, "https://www.threads.com/share/xyz", nil, nil)

	if msgs, _ := sent.snapshot(); len(msgs) != 1 || msgs[0] != "hello" {
		t.Fatalf("unexpected messages: %v", msgs)
	}
	if _, ok, _ := st.GetPostCache("https://www.threads.com/@a/post/ABC"); !ok {
		t.Fatal("expected the cache to be keyed by the resolved post URL")
	}
}

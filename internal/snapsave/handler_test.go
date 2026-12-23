package snapsave

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-telegram/bot"

	smd "github.com/grepfruitx/snapmedia-downloader"

	"github.com/grepfruitx/instgobot/internal/messages"
	"github.com/grepfruitx/instgobot/internal/store"
)

func TestHandleUnderlineEnding(t *testing.T) {
	if got := handleUnderlineEnding("https://instagram.com/someuser_"); got != "https://instagram.com/someuser_/" {
		t.Fatalf("got %q", got)
	}
	if got := handleUnderlineEnding("https://instagram.com/someuser"); got != "https://instagram.com/someuser" {
		t.Fatalf("got %q", got)
	}
}

func TestExtractTweetID(t *testing.T) {
	cases := map[string]string{
		"https://x.com/user/status/12345":      "12345",
		"https://x.com/user/status/12345?s=20": "12345",
		"https://twitter.com/user/status/999/": "",
	}
	for url, want := range cases {
		if got := extractTweetID(url); got != want {
			t.Errorf("extractTweetID(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestInstagramStoriesPageRe(t *testing.T) {
	if !instagramStoriesPageRe.MatchString("https://www.instagram.com/stories/someuser/") {
		t.Fatal("expected match for stories page")
	}
	if instagramStoriesPageRe.MatchString("https://www.instagram.com/reel/abc123/") {
		t.Fatal("expected no match for reel link")
	}
}

func TestInstagramHighlightRe(t *testing.T) {
	for url, want := range map[string]bool{
		"https://www.instagram.com/s/aGlnaGxpZ2h0OjE3?story_media_id=1":   true,
		"https://www.instagram.com/stories/highlights/17932452632139160/": true,
		"https://www.instagram.com/stories/someuser/123/":                 false,
		"https://www.instagram.com/share/Q-w_mL3a3":                       false,
		"https://www.instagram.com/reel/abc123/":                          false,
	} {
		if got := instagramHighlightRe.MatchString(url); got != want {
			t.Errorf("%s: got %v", url, got)
		}
	}
}

func TestPrivatePostIsRecordedButNotReported(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var texts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		texts = append(texts, r.FormValue("text"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":0,"chat":{"id":1,"type":"private"}}}`))
	}))
	defer srv.Close()
	b, err := bot.New("test-token", bot.WithServerURL(srv.URL), bot.WithSkipGetMe())
	if err != nil {
		t.Fatal(err)
	}
	orig := download
	download = func(string, *smd.Options) *smd.Response {
		return &smd.Response{Message: "Error: Video is private.", Private: true}
	}
	defer func() { download = orig }()

	Process(t.Context(), b, st, 7, "https://www.instagram.com/p/abc/", "@admin", nil, nil)

	if len(texts) != 1 || texts[0] != messages.SnapsavePrivate {
		t.Errorf("expected only the user-facing text, got %q", texts)
	}
	if recent, err := st.GetRecentErrors(10); err != nil || len(recent) != 1 {
		t.Errorf("expected one recorded error, got %v, err %v", recent, err)
	}
}

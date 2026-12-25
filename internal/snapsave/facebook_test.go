package snapsave

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-telegram/bot"

	smd "github.com/grepfruitx/snapmedia-downloader"

	"github.com/grepfruitx/instgobot/internal/config"
	"github.com/grepfruitx/instgobot/internal/messages"
	"github.com/grepfruitx/instgobot/internal/store"
)

func TestFacebookLink(t *testing.T) {
	for message, want := range map[string]string{
		"https://www.facebook.com/share/p/abc/":       "https://www.facebook.com/share/p/abc/",
		"Смотри https://fb.watch/abc/ класс":          "https://fb.watch/abc/",
		"http://127.0.0.1/?facebook.com":              "",
		"https://facebook.com.evil.example/share/abc": "",
		"https://notfacebook.com/share/abc":           "",
		"--exec facebook.com":                         "",
	} {
		if got, ok := facebookLink(message); got != want || ok != (want != "") {
			t.Errorf("facebookLink(%q) = %q, %v", message, got, ok)
		}
	}
}

func TestFetchFacebookPreview(t *testing.T) {
	const page = `<meta property="og:image" content="https://cdn.example/a.jpg?x=1&amp;y=2" />`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targets := map[string]string{"/share/post": "/123/posts/456/", "/share/closed": "/login/?next=x", "/share/profile": "/some.user", "/share/empty": "/groups/1/permalink/2/"}
		if target, ok := targets[r.URL.Path]; ok {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		if !strings.Contains(r.URL.Path, "permalink") {
			_, _ = w.Write([]byte(page))
		}
	}))
	defer srv.Close()

	for path, want := range map[string]facebookPreview{
		"/share/post":    {Cover: "https://cdn.example/a.jpg?x=1&y=2"},
		"/share/closed":  {Login: true},
		"/share/profile": {NotPost: true},
		"/share/empty":   {},
	} {
		got, err := fetchFacebookPreview(t.Context(), srv.URL+path)
		if got != want || (err != nil) != (want == facebookPreview{}) {
			t.Errorf("%s: got %+v, err %v", path, got, err)
		}
	}
}

func TestFacebookFallback(t *testing.T) {
	const post, reel = "https://www.facebook.com/share/p/abc/", "https://www.facebook.com/share/r/abc/"
	noVideo := errors.New("no video")

	for name, tc := range map[string]struct {
		link     string
		response smd.Response
		videoErr error
		preview  facebookPreview
		pageErr  error
		method   string
		text     string
		success  bool
		errors   int
	}{
		"video":          {link: reel, method: "sendVideo", success: true},
		"empty response": {link: reel, response: smd.Response{Success: true}, method: "sendVideo", success: true},
		"cover":          {link: post, videoErr: noVideo, preview: facebookPreview{Cover: "cdn"}, method: "sendPhoto", text: config.BotTag, success: true},
		"reel cover":     {link: reel, videoErr: noVideo, preview: facebookPreview{Cover: "cdn"}, method: "sendPhoto", text: config.BotTag},
		"login":          {link: post, videoErr: noVideo, preview: facebookPreview{Login: true}, method: "sendMessage", text: messages.FacebookClosed, errors: 1},
		"private":        {link: reel, response: smd.Response{Private: true}, videoErr: noVideo, pageErr: noVideo, method: "sendMessage", text: messages.FacebookClosed, errors: 1},
		"profile":        {link: post, videoErr: noVideo, preview: facebookPreview{NotPost: true}, method: "sendMessage", text: messages.FacebookNotPost, errors: 1},
		"broken":         {link: post, videoErr: noVideo, pageErr: noVideo, method: "sendMessage", text: "@admin"},
	} {
		t.Run(name, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "test.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			var method, text string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/media" {
					_, _ = w.Write([]byte("data"))
					return
				}
				if m := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]; m != "sendChatAction" && r.FormValue("chat_id") == "7" {
					method, text = m, r.FormValue("text")+r.FormValue("caption")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":0,"chat":{"id":1,"type":"private"}}}`))
			}))
			defer srv.Close()
			b, err := bot.New("test-token", bot.WithServerURL(srv.URL), bot.WithSkipGetMe())
			if err != nil {
				t.Fatal(err)
			}

			origDownload, origVideo, origPreview := download, extractFacebookVideo, loadFacebookPreview
			defer func() { download, extractFacebookVideo, loadFacebookPreview = origDownload, origVideo, origPreview }()
			download = func(_ string, o *smd.Options) *smd.Response {
				if o.Timeout != facebookServiceTimeout {
					t.Errorf("timeout = %v", o.Timeout)
				}
				return &tc.response
			}
			extractFacebookVideo = func(context.Context, string) (string, error) { return srv.URL + "/media", tc.videoErr }
			loadFacebookPreview = func(context.Context, string) (facebookPreview, error) {
				if tc.preview.Cover != "" {
					tc.preview.Cover = srv.URL + "/media"
				}
				return tc.preview, tc.pageErr
			}

			Process(t.Context(), b, st, 7, tc.link, "@admin", nil, nil)

			if method != tc.method || !strings.Contains(text, tc.text) {
				t.Errorf("sent %s %q", method, text)
			}
			w, err := st.GetRecentWindow("facebook", time.Time{}, 10)
			if err != nil || w.Total != 1 || (w.Successful == 1) != tc.success {
				t.Errorf("recorded %+v, err %v", w, err)
			}
			if recent, _ := st.GetRecentErrors(10); len(recent) != tc.errors {
				t.Errorf("recorded %d errors, want %d", len(recent), tc.errors)
			}
		})
	}
}

func TestFacebookQueryLinksAreNotCached(t *testing.T) {
	for link, want := range map[string]bool{
		"https://www.facebook.com/watch?v=1":                   true,
		"https://www.facebook.com/watch/?v=1":                  true,
		"https://www.facebook.com/permalink.php?story_fbid=1":  true,
		"https://www.facebook.com/photo/?fbid=1":               true,
		"https://www.facebook.com/share/r/abc/?mibextid=wwXIf": false,
		"https://www.facebook.com/reel/123":                    false,
	} {
		if got := facebookQueryIDRe.MatchString(link); got != want {
			t.Errorf("%s: got %v", link, got)
		}
	}
}

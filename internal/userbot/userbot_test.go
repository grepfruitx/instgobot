package userbot

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-telegram/bot"
	"github.com/gotd/td/tg"

	"github.com/grepfruitx/instgobot/internal/messages"
	"github.com/grepfruitx/instgobot/internal/store"
)

func TestRawChannelID(t *testing.T) {
	got, err := rawChannelID(-1001724666497)
	if err != nil {
		t.Fatalf("rawChannelID: %v", err)
	}
	if got != 1724666497 {
		t.Fatalf("got %d, want 1724666497", got)
	}
}

func TestRawChannelIDRejectsNonChannelStyle(t *testing.T) {
	if _, err := rawChannelID(-542142955); err == nil {
		t.Fatal("expected error for a plain user-style chat id")
	}
}

func TestBestPhotoSizePicksLargest(t *testing.T) {
	sizes := []tg.PhotoSizeClass{
		&tg.PhotoSize{Type: "s", W: 100, H: 100, Size: 1000},
		&tg.PhotoSize{Type: "y", W: 1280, H: 720, Size: 50000},
		&tg.PhotoSize{Type: "m", W: 320, H: 180, Size: 5000},
		&tg.PhotoStrippedSize{Type: "i"},
	}
	typ, size := bestPhotoSize(sizes)
	if typ != "y" {
		t.Fatalf("got type %q, want %q", typ, "y")
	}
	if size != 50000 {
		t.Fatalf("got size %d, want 50000", size)
	}
}

func TestBestPhotoSizeNoUsableSizes(t *testing.T) {
	sizes := []tg.PhotoSizeClass{&tg.PhotoStrippedSize{Type: "i"}}
	typ, size := bestPhotoSize(sizes)
	if typ != "" || size != 0 {
		t.Fatalf("got (%q, %d), want (\"\", 0)", typ, size)
	}
}

func TestIsNoAccessError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("rpc error: CHANNEL_PRIVATE"), true},
		{errors.New("Could not find the input entity"), true},
		{errors.New("some unrelated network error"), false},
	}
	for _, c := range cases {
		if got := isNoAccessError(c.err); got != c.want {
			t.Errorf("isNoAccessError(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestExtractDownloadablePhoto(t *testing.T) {
	media := &tg.MessageMediaPhoto{}
	media.SetPhoto(&tg.Photo{
		ID: 1, AccessHash: 2,
		Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", W: 800, H: 600, Size: 12345}},
	})
	loc, kind, size, ok := extractDownloadable(media)
	if !ok {
		t.Fatal("expected ok")
	}
	if kind != mediaPhoto {
		t.Fatalf("expected mediaPhoto, got %v", kind)
	}
	if size != 12345 {
		t.Fatalf("expected size 12345, got %d", size)
	}
	if _, isPhotoLoc := loc.(*tg.InputPhotoFileLocation); !isPhotoLoc {
		t.Fatalf("expected *tg.InputPhotoFileLocation, got %T", loc)
	}
}

func TestExtractDownloadableDocument(t *testing.T) {
	media := &tg.MessageMediaDocument{}
	media.SetDocument(&tg.Document{ID: 1, AccessHash: 2, Size: 98765})
	loc, kind, size, ok := extractDownloadable(media)
	if !ok {
		t.Fatal("expected ok")
	}
	if kind != mediaVideo {
		t.Fatalf("expected mediaVideo, got %v", kind)
	}
	if size != 98765 {
		t.Fatalf("expected size 98765, got %d", size)
	}
	if _, isDocLoc := loc.(*tg.InputDocumentFileLocation); !isDocLoc {
		t.Fatalf("expected *tg.InputDocumentFileLocation, got %T", loc)
	}
}

func TestExtractDownloadableUnsupported(t *testing.T) {
	if _, _, _, ok := extractDownloadable(&tg.MessageMediaEmpty{}); ok {
		t.Fatal("expected not ok for empty media")
	}
}

func TestCheckSize(t *testing.T) {
	if err := checkSize(1024); err != nil {
		t.Fatalf("expected small size to pass, got %v", err)
	}
	if err := checkSize(60 * 1024 * 1024); err == nil {
		t.Fatal("expected oversized media to fail")
	}
}

func TestFailureText(t *testing.T) {
	cases := []struct {
		err    string
		target string
		want   string
		ok     bool
	}{
		{"resolve: rpcDoRequest: rpc error code 400: USERNAME_NOT_OCCUPIED", "gefronv", "@gefronv", true},
		{"validate domain: must not end with '_'", "gefronv", "@gefronv", true},
		{"can't resolve PeerChannel{ChannelID:2532557204}", "", "закрытый канал", true},
		{"rpc error code 400: CHANNEL_PRIVATE", "gefronv", "закрытый канал", true},
		{"context deadline exceeded", "gefronv", "", false},
	}
	for _, c := range cases {
		got, ok := failureText(errors.New(c.err), c.target, messages.ChannelNoAccessFmt)
		if ok != c.ok || !strings.Contains(got, c.want) {
			t.Errorf("failureText(%q) = %q, %v", c.err, got, ok)
		}
	}
	if _, ok := failureText(nil, "gefronv", messages.StoriesNoAccessFmt); ok {
		t.Error("nil error must not be classified")
	}
}

func TestReportsNameTheRequesterNotTheTarget(t *testing.T) {
	alice, name := "alice", "Alice"
	cases := map[string]Requester{
		"@alice": {ChatID: 7, Username: &alice, FirstName: &name},
		"ID: 7":  {ChatID: 7},
	}
	for who, from := range cases {
		t.Run(who, func(t *testing.T) {
			var mu sync.Mutex
			var texts []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				texts = append(texts, r.FormValue("text"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"date":0,"chat":{"id":1,"type":"private"}}}`)
			}))
			defer srv.Close()
			b, err := bot.New("test-token", bot.WithServerURL(srv.URL), bot.WithSkipGetMe())
			if err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(filepath.Join(t.TempDir(), "test.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			h := New(nil, b, st)

			h.genericStoriesFailure(t.Context(), from, &loadingHandle{h: h, chatID: 7}, "@gefronv", "gefronv", errors.New("boom"))
			h.genericPostFailure(t.Context(), from, &loadingHandle{h: h, chatID: 7}, "t.me/c/1/2", "", errors.New("boom"))
			all := strings.Join(texts, "\n")
			for _, want := range []string{
				fmt.Sprintf("У пользователя %s произошла ошибка при сообщении \"@gefronv\"", who),
				fmt.Sprintf("У пользователя %s произошла ошибка при сообщении \"t.me/c/1/2\"", who),
			} {
				if !strings.Contains(all, want) {
					t.Errorf("missing %q in:\n%s", want, all)
				}
			}

			texts = nil
			h.genericStoriesFailure(t.Context(), from, &loadingHandle{h: h, chatID: 7}, "@gefronv", "gefronv", errors.New("USERNAME_NOT_OCCUPIED"))
			if len(texts) != 1 || !strings.Contains(texts[0], "Не удалось найти @gefronv") {
				t.Errorf("expected only the user-facing text, got %q", texts)
			}

			recent, err := st.GetRecentErrors(10)
			if err != nil || len(recent) != 1 || recent[0].ErrorMessage != "USERNAME_NOT_OCCUPIED" {
				t.Errorf("a failure hidden from the admin must still be in the errors table, got %v, err %v", recent, err)
			}

			users, err := st.GetUsers(10)
			if err != nil || len(users) != 1 {
				t.Fatalf("users %v, err %v", users, err)
			}
			if got := users[0].Username; (got == nil) != (from.Username == nil) || got != nil && *got != alice {
				t.Errorf("stored username %v", got)
			}
		})
	}
}

package admin

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/grepfruitx/instgobot/internal/config"
	"github.com/grepfruitx/instgobot/internal/store"
)

func record(t *testing.T, st *store.Store, user int64, ok bool) {
	t.Helper()
	const url = "https://vt.tiktok.com/x"
	if err := st.RecordDownload(user, url, "tiktok", "video", ok, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !ok {
		msg := url
		if err := st.RecordError(user, "snapsave download", "service is broken", &msg, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckDropsAlertsOnceWithDetails(t *testing.T) {
	st := newTestStore(t)
	b, sent := newTestBotCapturingMessages(t)
	h := New(b, st, nil, nil, "")
	for i := range 30 {
		record(t, st, int64(i), true)
	}
	h.checkDrops(t.Context())
	if len(*sent) != 0 {
		t.Fatalf("healthy platform alerted: %v", *sent)
	}

	for i := range 12 {
		record(t, st, int64(i), false)
	}
	h.checkDrops(t.Context())
	h.checkDrops(t.Context())
	if len(*sent) != len(config.AdminUserIDs) {
		t.Fatalf("expected one alert per admin, got %d", len(*sent))
	}
	text := (*sent)[0].Text
	for _, want := range []string{"TIKTOK", "(20) успешны только 8, это 40%", "Обычно успешны 100%", "ошибками: 12", "service is broken", "/poff tiktok"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}

	for i := range 20 {
		record(t, st, int64(i), true)
	}
	h.checkDrops(t.Context())
	for i := range 20 {
		record(t, st, int64(i), false)
	}
	h.checkDrops(t.Context())
	if len(*sent) != 2*len(config.AdminUserIDs) {
		t.Fatalf("expected a second alert after recovery, got %d messages", len(*sent))
	}
}

func TestCheckDropsStaysQuiet(t *testing.T) {
	cases := map[string]func(*testing.T, *Handler, *store.Store){
		"too few downloads": func(t *testing.T, _ *Handler, st *store.Store) {
			for i := range dropMinDownloads - 1 {
				record(t, st, int64(i), false)
			}
		},
		"one user with a bad link": func(t *testing.T, _ *Handler, st *store.Store) {
			for range 20 {
				record(t, st, 1, false)
			}
		},
		"platform already disabled": func(t *testing.T, _ *Handler, st *store.Store) {
			for i := range 20 {
				record(t, st, int64(i), false)
			}
			if err := st.SetPlatformDisabled("tiktok", true); err != nil {
				t.Fatal(err)
			}
		},
		"failures before the platform was enabled again": func(t *testing.T, h *Handler, st *store.Store) {
			for i := range 20 {
				record(t, st, int64(i), false)
			}
			time.Sleep(5 * time.Millisecond)
			h.drops.reset("tiktok")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			st := newTestStore(t)
			b, sent := newTestBotCapturingMessages(t)
			h := New(b, st, nil, nil, "")
			setup(t, h, st)
			h.checkDrops(t.Context())
			if len(*sent) != 0 {
				t.Fatalf("unexpected alert: %v", *sent)
			}
		})
	}
}

func TestDisableCallback(t *testing.T) {
	st := newTestStore(t)
	b, _ := newTestBotCapturingMessages(t)
	h := New(b, st, nil, nil, "")
	admin := config.AdminUserIDs[0]

	if h.HandleCallback(t.Context(), 1, admin, 5, "yt:1:audio") {
		t.Fatal("foreign callback must be left to others")
	}
	h.HandleCallback(t.Context(), 1, 999, 5, "poff:tiktok")
	if off, err := st.IsPlatformDisabled("tiktok"); err != nil || off {
		t.Fatal(errors.Join(err, errors.New("a non-admin disabled the platform")))
	}
	h.HandleCallback(t.Context(), admin, admin, 5, "poff:tiktok")
	if off, _ := st.IsPlatformDisabled("tiktok"); !off {
		t.Fatal("the admin button did nothing")
	}
}

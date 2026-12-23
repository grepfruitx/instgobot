package admin

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/grepfruitx/instgobot/internal/config"
	"github.com/grepfruitx/instgobot/internal/platform"
	"github.com/grepfruitx/instgobot/internal/store"
	"github.com/grepfruitx/instgobot/internal/telegramapi"
)

const (
	dropCheckEvery     = 5 * time.Minute
	dropWindow         = 20
	dropMinDownloads   = 10
	dropMinFailedUsers = 3
	dropAlertBelow     = 50.0
	dropRecoveredAt    = 70.0
	dropErrorMaxRunes  = 200
	disableCallback    = "poff:"
)

type dropWatch struct {
	mu      sync.Mutex
	since   map[string]time.Time
	alerted map[string]bool
	started time.Time
}

func newDropWatch() *dropWatch {
	return &dropWatch{since: map[string]time.Time{}, alerted: map[string]bool{}, started: time.Now()}
}

func (d *dropWatch) windowStart(plat string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.since[plat]; ok {
		return t
	}
	return d.started
}

func (d *dropWatch) reset(plat string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.since[plat] = time.Now()
	delete(d.alerted, plat)
}

func (d *dropWatch) shouldAlert(plat string, w store.RecentWindow) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if w.Total < dropMinDownloads {
		return false
	}
	if d.alerted[plat] {
		if w.Rate() >= dropRecoveredAt {
			delete(d.alerted, plat)
		}
		return false
	}
	if w.Rate() >= dropAlertBelow || w.FailedUsers < dropMinFailedUsers {
		return false
	}
	d.alerted[plat] = true
	return true
}

func (h *Handler) WatchDrops(ctx context.Context) {
	t := time.NewTicker(dropCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.checkDrops(ctx)
		}
	}
}

func (h *Handler) checkDrops(ctx context.Context) {
	for _, plat := range platform.SupportedPlatforms {
		disabled, err := h.st.IsPlatformDisabled(plat)
		if err != nil || disabled {
			continue
		}
		w, err := h.st.GetRecentWindow(plat, h.drops.windowStart(plat), dropWindow)
		if err != nil {
			slog.Error("drop check failed", "platform", plat, "error", err)
			continue
		}
		if h.drops.shouldAlert(plat, w) {
			h.sendDropAlert(ctx, plat, w)
		}
	}
}

func dropAlertText(plat string, w store.RecentWindow) string {
	name := strings.ToUpper(plat)
	var sb strings.Builder
	fmt.Fprintf(&sb, "Просадка скачиваний: %s\n\n", name)
	fmt.Fprintf(&sb, "Из последних загрузок (%d) успешны только %d, это %.0f%%.", w.Total, w.Successful, w.Rate())
	if w.HasUsualRate {
		fmt.Fprintf(&sb, " Обычно успешны %.0f%%.", w.UsualRate)
	}
	fmt.Fprintf(&sb, "\nПользователей с ошибками: %d.\n", w.FailedUsers)
	if w.TopError != "" {
		msg := []rune(strings.TrimSpace(w.TopError))
		if len(msg) > dropErrorMaxRunes {
			msg = append(msg[:dropErrorMaxRunes], '…')
		}
		fmt.Fprintf(&sb, "\nСамая частая ошибка (%d):\n%s\n", w.TopErrorCount, string(msg))
	}
	fmt.Fprintf(&sb, "\nОтключить %s, пока не починим? Пользователи попадут в список ожидания и получат сообщение, когда платформа снова заработает.\n\n", name)
	fmt.Fprintf(&sb, "Отключить: /poff %s\nВключить обратно: /pon %s", plat, plat)
	return sb.String()
}

func (h *Handler) sendDropAlert(ctx context.Context, plat string, w store.RecentWindow) {
	for _, adminID := range config.AdminUserIDs {
		if _, err := telegramapi.SafeSendMessage(ctx, h.b, &bot.SendMessageParams{
			ChatID: adminID,
			Text:   dropAlertText(plat, w),
			ReplyMarkup: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{{
				Text: "Отключить " + strings.ToUpper(plat), CallbackData: disableCallback + plat,
			}}}},
		}); err != nil {
			slog.Warn("failed to send drop alert", "admin_id", adminID, "error", err)
		}
	}
}

func (h *Handler) HandleCallback(ctx context.Context, chatID, userID int64, messageID int, data string) bool {
	plat, ok := strings.CutPrefix(data, disableCallback)
	if !ok {
		return false
	}
	if !config.IsAdmin(userID) {
		return true
	}
	if messageID != 0 {
		_, _ = h.b.EditMessageReplyMarkup(ctx, &bot.EditMessageReplyMarkupParams{
			ChatID: chatID, MessageID: messageID, ReplyMarkup: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{}},
		})
	}
	h.handlePlatformToggle(ctx, chatID, []string{plat}, true)
	return true
}

package snapsave

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	smd "github.com/grepfruitx/snapmedia-downloader"

	"github.com/grepfruitx/instgobot/internal/config"
	"github.com/grepfruitx/instgobot/internal/media"
	"github.com/grepfruitx/instgobot/internal/messages"
	"github.com/grepfruitx/instgobot/internal/store"
	"github.com/grepfruitx/instgobot/internal/telegramapi"
)

const (
	facebookServiceTimeout = 12 * time.Second
	facebookServiceRetry   = 2
	facebookVideoTimeout   = 45 * time.Second
	facebookPreviewTimeout = 15 * time.Second
	facebookPreviewUA      = "facebookexternalhit/1.1"
	maxPreviewBytes        = 4 << 20
	maxConcurrentExtracts  = 2
)

var (
	linkRe              = regexp.MustCompile(`https?://\S+`)
	facebookVideoLinkRe = regexp.MustCompile(`/share/[vr]/|/reel/|/videos/|/watch\b|fb\.watch/`)
	facebookPostRe      = regexp.MustCompile(`/(?:posts|permalink|photos|videos|reel|watch)(?:/|$)|/(?:permalink|photo|story)\.php$|/photo/?$`)
	facebookQueryIDRe   = regexp.MustCompile(`facebook\.com/(?:watch|photo|[a-z]+\.php)/?\?`)
	facebookLoginRe     = regexp.MustCompile(`^/login(?:\.php)?(?:/|$)`)
	ogImageRe           = regexp.MustCompile(`og:image"\s+content="([^"]+)"`)

	ytDlpPath            = "yt-dlp"
	extractSlots         = make(chan struct{}, maxConcurrentExtracts)
	previewClient        = &http.Client{Timeout: facebookPreviewTimeout}
	extractFacebookVideo = ytDlpFacebookVideo
	loadFacebookPreview  = fetchFacebookPreview
)

func SetYtDlpPath(path string) {
	ytDlpPath = path
}

type facebookPreview struct {
	Cover   string
	Login   bool
	NotPost bool
}

func facebookLink(message string) (string, bool) {
	raw := linkRe.FindString(message)
	u, err := url.Parse(raw)
	if raw == "" || err != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	for _, domain := range []string{"facebook.com", "fb.com", "fb.watch"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return raw, true
		}
	}
	return "", false
}

func ytDlpFacebookVideo(ctx context.Context, link string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, facebookVideoTimeout)
	defer cancel()

	select {
	case extractSlots <- struct{}{}:
		defer func() { <-extractSlots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}

	cmd := exec.CommandContext(ctx, ytDlpPath, "--no-playlist", "--no-cache-dir", "--no-warnings", "-f", "hd/sd", "-g", "--", link)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("yt-dlp: %s: %w", strings.TrimSpace(stderr.String()), err)
	}
	video, _, _ := strings.Cut(strings.TrimSpace(stdout.String()), "\n")
	if !strings.HasPrefix(video, "https://") {
		return "", errors.New("yt-dlp: no video url")
	}
	return video, nil
}

func fetchFacebookPreview(ctx context.Context, link string) (facebookPreview, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return facebookPreview{}, err
	}
	req.Header.Set("User-Agent", facebookPreviewUA)

	resp, err := previewClient.Do(req)
	if err != nil {
		return facebookPreview{}, fmt.Errorf("facebook preview: %w", err)
	}
	defer resp.Body.Close()

	if facebookLoginRe.MatchString(resp.Request.URL.Path) {
		return facebookPreview{Login: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return facebookPreview{}, fmt.Errorf("facebook preview: status %d", resp.StatusCode)
	}
	if !facebookPostRe.MatchString(resp.Request.URL.Path) {
		return facebookPreview{NotPost: true}, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPreviewBytes))
	if err != nil {
		return facebookPreview{}, fmt.Errorf("facebook preview: %w", err)
	}
	m := ogImageRe.FindSubmatch(body)
	if m == nil {
		return facebookPreview{}, errors.New("facebook preview: no image")
	}
	return facebookPreview{Cover: html.UnescapeString(string(m[1]))}, nil
}

func recoverFacebook(ctx context.Context, b *bot.Bot, st *store.Store, chatID int64, message, adminUsername string, failed *smd.Response, username, firstName *string) *smd.Response {
	reason := failed.Message
	if reason == "" {
		reason = "no media in response"
	}

	var video string
	var preview facebookPreview
	var videoErr, previewErr error
	link, ok := facebookLink(message)
	if !ok {
		videoErr = errors.New("no facebook link in message")
	} else {
		_ = telegramapi.WithChatActionErr(ctx, b, chatID, models.ChatActionUploadVideo, func() error {
			if video, videoErr = extractFacebookVideo(ctx, link); videoErr != nil {
				preview, previewErr = loadFacebookPreview(ctx, link)
			}
			return nil
		})
	}

	if ok && videoErr == nil {
		slog.Info("facebook video served by yt-dlp", "reason", reason)
		return &smd.Response{Success: true, Data: &smd.Data{Media: []smd.Media{{Type: smd.MediaVideo, URL: video}}}}
	}

	cause := errors.Join(errors.New(reason), videoErr, previewErr)
	isVideo := facebookVideoLinkRe.MatchString(link)

	if preview.Cover != "" {
		sent, _ := media.ProcessSinglePhoto(ctx, b, st, chatID, preview.Cover, media.Post{
			Platform: "facebook",
			Username: username,
			Caption:  messages.FacebookCoverOnly + "\n\n" + config.BotTag,
		})
		if isVideo {
			telegramapi.SendErrorToAdmin(ctx, b, cause, "snapsave download", message, &chatID, username)
		}
		st.RecordDownloadLogged(chatID, message, "facebook", "photo", sent && !isVideo, username, firstName)
		return nil
	}

	expected := true
	switch {
	case preview.NotPost:
		telegramapi.SendText(ctx, b, chatID, messages.FacebookNotPost)
	case preview.Login || failed.Private:
		telegramapi.SendText(ctx, b, chatID, messages.FacebookClosed)
	default:
		expected = false
		telegramapi.SendText(ctx, b, chatID, fmt.Sprintf(messages.SnapsaveFailedFmt, adminUsername))
		telegramapi.SendErrorToAdmin(ctx, b, cause, "snapsave download", message, &chatID, username)
	}
	if expected {
		if err := st.RecordError(chatID, "snapsave download", cause.Error(), &message, username, firstName); err != nil {
			slog.Warn("failed to record error", "error", err)
		}
	}
	st.RecordDownloadLogged(chatID, message, "facebook", "unknown", false, username, firstName)
	return nil
}

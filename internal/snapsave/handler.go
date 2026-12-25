package snapsave

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	smd "github.com/grepfruitx/snapmedia-downloader"

	"github.com/grepfruitx/instgobot/internal/config"
	"github.com/grepfruitx/instgobot/internal/media"
	"github.com/grepfruitx/instgobot/internal/messages"
	"github.com/grepfruitx/instgobot/internal/platform"
	"github.com/grepfruitx/instgobot/internal/store"
	"github.com/grepfruitx/instgobot/internal/telegramapi"
)

const chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"

func handleUnderlineEnding(text string) string {
	if strings.HasSuffix(text, "_") {
		return text + "/"
	}
	return text
}

var (
	instagramStoriesPageRe = regexp.MustCompile(`instagram\.com/stories/[^/]+/?$`)
	instagramHighlightRe   = regexp.MustCompile(`instagram\.com/(?:s|stories/highlights)/[^/?]+`)
)

const maxHighlightItems = 20

var download = smd.Download

func Process(ctx context.Context, b *bot.Bot, st *store.Store, chatID int64, message string, adminUsername string, username, firstName *string) {
	plat := platform.DetectPlatform(message)

	downloadTarget := message
	if plat == "instagram" {
		if igUsername, ok := platform.GetInstagramProfileUsername(message); ok {
			downloadTarget = platform.ToInstagramStoriesLink(igUsername)
		}
	}

	isHighlight := instagramHighlightRe.MatchString(downloadTarget)
	isEphemeralStoriesPage := isHighlight || instagramStoriesPageRe.MatchString(platform.NormalizePostURL(downloadTarget))
	var postURL *string
	if !isEphemeralStoriesPage && !facebookQueryIDRe.MatchString(message) {
		u := platform.NormalizePostURL(message)
		postURL = &u
	}

	if postURL != nil {
		if cached, ok, _ := st.GetPostCache(*postURL); ok && cached.HasMedia() {
			cachedPost := media.Post{Platform: plat, Username: username, URL: postURL}
			if media.SendCachedPost(ctx, b, st, chatID, *postURL, cached.PhotoCount, cached.VideoCount, cachedPost) {
				_ = st.RecordCacheEvent(plat, true)
				mediaType := "video"
				if cached.PhotoCount > 0 {
					mediaType = "photo"
				}
				st.RecordDownloadLogged(chatID, message, plat, mediaType, true, username, firstName)
				return
			}
			_ = st.RecordCacheEvent(plat, false)
		}
	}

	formatted := handleUnderlineEnding(downloadTarget)
	opts := &smd.Options{Retry: 3, RetryDelay: 500 * time.Millisecond, UserAgent: chromeUA}
	if plat == "facebook" {
		opts.Retry, opts.Timeout = facebookServiceRetry, facebookServiceTimeout
	}
	resp := download(formatted, opts)

	if plat == "facebook" && (!resp.Success || resp.Data == nil || len(resp.Data.Media) == 0) {
		if resp = recoverFacebook(ctx, b, st, chatID, message, adminUsername, resp, username, firstName); resp == nil {
			return
		}
	}

	if !resp.Success {
		if plat == "twitter" {
			processTweetImageFallback(ctx, b, st, chatID, message, plat, username, firstName)
			return
		}

		if resp.Private {
			telegramapi.SendText(ctx, b, chatID, messages.SnapsavePrivate)
			if err := st.RecordError(chatID, "snapsave download", resp.Message, &message, username, firstName); err != nil {
				slog.Warn("failed to record error", "error", err)
			}
			st.RecordDownloadLogged(chatID, message, plat, "unknown", false, username, firstName)
			return
		}

		telegramapi.SendText(ctx, b, chatID, fmt.Sprintf(
			messages.SnapsaveFailedFmt,
			adminUsername,
		))
		telegramapi.SendErrorToAdmin(ctx, b, errors.New(resp.Message), "snapsave download", message, &chatID, username)
		st.RecordDownloadLogged(chatID, message, plat, "unknown", false, username, firstName)
		return
	}

	if resp.Data == nil || len(resp.Data.Media) == 0 {
		telegramapi.SendText(ctx, b, chatID, messages.MediaDownloadFailed)
		telegramapi.SendErrorToAdmin(ctx, b, errors.New("no media in response"), "media check", message, &chatID, username)
		st.RecordDownloadLogged(chatID, message, plat, "unknown", false, username, firstName)
		return
	}

	items := resp.Data.Media
	if isHighlight && len(items) > maxHighlightItems {
		telegramapi.SendText(ctx, b, chatID, fmt.Sprintf(messages.HighlightTruncatedFmt, len(items), maxHighlightItems))
		items = items[:maxHighlightItems]
	}

	var videos, photos []string
	for _, m := range items {
		if m.URL == "" {
			continue
		}
		switch m.Type {
		case smd.MediaVideo:
			videos = append(videos, m.URL)
		case smd.MediaImage:
			photos = append(photos, m.URL)
		}
	}

	if len(videos) == 0 && len(photos) == 0 {
		if plat == "twitter" {
			processTweetImageFallback(ctx, b, st, chatID, message, plat, username, firstName)
			return
		}
		telegramapi.SendText(ctx, b, chatID, messages.MediaDownloadFailed)
		telegramapi.SendErrorToAdmin(ctx, b, errors.New("media items had no usable url"), "media check", message, &chatID, username)
		st.RecordDownloadLogged(chatID, message, plat, "unknown", false, username, firstName)
		return
	}

	post := media.Post{Platform: plat, Username: username, URL: postURL}

	var photoOK, videoOK bool
	switch len(photos) {
	case 1:
		photoOK, _ = media.ProcessSinglePhoto(ctx, b, st, chatID, photos[0], post)
	default:
		if len(photos) > 1 {
			photoOK, _ = media.ProcessMediaGroup(ctx, b, st, chatID, photos, media.KindPhoto, post)
		}
	}
	switch len(videos) {
	case 1:
		videoOK, _ = media.ProcessSingleVideo(ctx, b, st, chatID, videos[0], post)
	default:
		if len(videos) > 1 {
			videoOK, _ = media.ProcessMediaGroup(ctx, b, st, chatID, videos, media.KindVideo, post)
		}
	}

	mediaType := "video"
	if len(photos) > 0 {
		mediaType = "photo"
	}
	ok := photoOK || videoOK
	if ok && postURL != nil && photoOK == (len(photos) > 0) && videoOK == (len(videos) > 0) {
		_ = st.SetPostCache(*postURL, len(photos), len(videos), "")
	}
	st.RecordDownloadLogged(chatID, message, plat, mediaType, ok, username, firstName)
}

const tweetImageCacheType = "tweet_image"

func processTweetImageFallback(ctx context.Context, b *bot.Bot, st *store.Store, chatID int64, message, plat string, username, firstName *string) {
	postURL := platform.NormalizePostURL(message)

	if cached, ok, _ := st.GetCachedFileID(postURL, tweetImageCacheType, 0); ok {
		if _, err := telegramapi.SafeSendPhoto(ctx, b, &bot.SendPhotoParams{
			ChatID: chatID, Photo: &models.InputFileString{Data: cached},
			Caption: config.BotTag, DisableNotification: true,
		}); err == nil {
			_ = st.RecordCacheEvent(plat, true)
			st.RecordDownloadLogged(chatID, message, plat, "image", true, username, firstName)
			return
		}
		_ = st.RecordCacheEvent(plat, false)
	} else {
		_ = st.RecordCacheEvent(plat, false)
	}

	imgBuf, err := convertTweetToImage(ctx, message)
	if err != nil || len(imgBuf) == 0 {
		telegramapi.SendText(ctx, b, chatID, messages.TweetImageFailed)
		if err == nil {
			err = errors.New("tweet to image conversion returned no data")
		}
		telegramapi.SendErrorToAdmin(ctx, b, err, "tweet to image", message, &chatID, username)
		st.RecordDownloadLogged(chatID, message, plat, "image", false, username, firstName)
		return
	}

	msg, _ := telegramapi.SafeSendPhoto(ctx, b, &bot.SendPhotoParams{
		ChatID: chatID, Photo: &models.InputFileUpload{Filename: "tweet.png", Data: bytes.NewReader(imgBuf)},
		Caption: config.BotTag, DisableNotification: true,
	})
	if msg != nil && len(msg.Photo) > 0 {
		st.SetCachedFileID(postURL, tweetImageCacheType, 0, msg.Photo[len(msg.Photo)-1].FileID)
	}
	st.RecordDownloadLogged(chatID, message, plat, "image", true, username, firstName)
}

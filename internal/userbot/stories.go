package userbot

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/gotd/td/tg"

	"github.com/grepfruitx/instgobot/internal/config"
	"github.com/grepfruitx/instgobot/internal/messages"
	"github.com/grepfruitx/instgobot/internal/telegramapi"
)

func (h *Handler) genericStoriesFailure(ctx context.Context, from Requester, loading *loadingHandle, sourceURL, target string, err error) bool {
	chatID := from.ChatID
	loading.delete(ctx)
	if text, ok := failureText(err, target, messages.StoriesNoAccessFmt); ok {
		h.sendText(ctx, chatID, text)
		h.recordError(from, err, "telegram stories download", sourceURL)
		h.record(from, sourceURL, "story", false)
		return false
	}
	h.sendText(ctx, chatID, fmt.Sprintf(messages.StoriesErrorFmt, config.BotTag))
	if err != nil {
		h.report(ctx, from, err, "telegram stories download", sourceURL)
	}
	h.record(from, sourceURL, "story", false)
	return false
}

func (h *Handler) DownloadStoryByID(ctx context.Context, from Requester, username string, storyID int) bool {
	chatID := from.ChatID
	sourceURL := fmt.Sprintf("t.me/%s/s/%d", username, storyID)
	loading := h.startLoading(ctx, chatID, messages.StoriesLoading)

	peer, err := h.client.Peers().Resolve(ctx, username)
	if err != nil {
		return h.genericStoriesFailure(ctx, from, loading, sourceURL, username, err)
	}

	result, err := h.client.API().StoriesGetStoriesByID(ctx, &tg.StoriesGetStoriesByIDRequest{
		Peer: peer.InputPeer(), ID: []int{storyID},
	})
	if err != nil {
		return h.genericStoriesFailure(ctx, from, loading, sourceURL, username, err)
	}

	if len(result.Stories) == 0 {
		loading.delete(ctx)
		h.sendText(ctx, chatID, fmt.Sprintf(messages.StoryNotFoundFmt, storyID, username, config.BotTag))
		h.record(from, sourceURL, "story", false)
		return false
	}

	storyMedia, ok := storyMediaOf(result.Stories[0])
	var loc tg.InputFileLocationClass
	var kind mediaKind
	var size int64
	if ok {
		loc, kind, size, ok = extractDownloadable(storyMedia)
	}
	if !ok {
		loading.delete(ctx)
		h.sendText(ctx, chatID, fmt.Sprintf(messages.StoryNoMediaFmt, storyID, config.BotTag))
		h.record(from, sourceURL, "story", false)
		return false
	}

	if err := checkSize(size); err != nil {
		loading.delete(ctx)
		h.sendText(ctx, chatID, fmt.Sprintf(messages.StoryTooLargeFmt, config.BotTag))
		h.record(from, sourceURL, "story", false)
		return false
	}

	stream := downloadMediaStream(ctx, h.client.API(), loc)
	_, sendErr := h.sendDownloadedMedia(ctx, chatID, kind, stream, config.BotTag)
	stream.Close()
	if sendErr != nil {
		return h.genericStoriesFailure(ctx, from, loading, sourceURL, username, sendErr)
	}

	loading.delete(ctx)
	h.record(from, sourceURL, "story", true)
	return true
}

func (h *Handler) DownloadStories(ctx context.Context, from Requester, username string) bool {
	chatID := from.ChatID
	sourceURL := "@" + username
	loading := h.startLoading(ctx, chatID, messages.StoriesLoading)

	peer, err := h.client.Peers().Resolve(ctx, username)
	if err != nil {
		return h.genericStoriesFailure(ctx, from, loading, sourceURL, username, err)
	}

	result, err := h.client.API().StoriesGetPeerStories(ctx, peer.InputPeer())
	if err != nil {
		return h.genericStoriesFailure(ctx, from, loading, sourceURL, username, err)
	}

	if len(result.Stories.Stories) == 0 {
		loading.delete(ctx)
		h.sendText(ctx, chatID, fmt.Sprintf(
			messages.StoriesNotFoundFmt,
			username, config.BotTag,
		))
		h.record(from, sourceURL, "story", false)
		return false
	}

	successCount := 0
	var photoBatch, videoBatch []string

	flush := func(batch *[]string, kind mediaKind, context string) {
		if len(*batch) == 0 {
			return
		}
		files := make([]*os.File, 0, len(*batch))
		media := make([]models.InputMedia, 0, len(*batch))
		for i, path := range *batch {
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			files = append(files, f)
			caption := ""
			if i == 0 {
				caption = config.BotTag
			}
			media = append(media, inputMediaFor(kind, f, fmt.Sprintf("attach://story%d", i), caption))
		}
		if len(media) > 0 {
			if _, err := telegramapi.SafeSendMediaGroup(ctx, h.b, &bot.SendMediaGroupParams{ChatID: chatID, Media: media, DisableNotification: true}); err != nil {
				h.report(ctx, from, err, context, sourceURL)
			}
		}
		for _, f := range files {
			f.Close()
			os.Remove(f.Name())
		}
		*batch = nil
	}

	for _, item := range result.Stories.Stories {
		storyMedia, ok := storyMediaOf(item)
		if !ok {
			continue
		}
		loc, kind, size, extractOK := extractDownloadable(storyMedia)
		if !extractOK {
			continue
		}
		if err := checkSize(size); err != nil {
			h.sendText(ctx, chatID, fmt.Sprintf(messages.StoryTooLargeFmt, config.BotTag))
			continue
		}

		path, err := downloadMediaToFile(ctx, h.client.API(), loc)
		if err != nil {
			var tooLarge *telegramapi.FileTooLargeError
			if errors.As(err, &tooLarge) {
				h.sendText(ctx, chatID, fmt.Sprintf(messages.StoryTooLargeFmt, config.BotTag))
			} else {
				h.report(ctx, from, err, "telegram stories download", sourceURL)
			}
			continue
		}

		successCount++
		if kind == mediaPhoto {
			photoBatch = append(photoBatch, path)
			if len(photoBatch) == 10 {
				flush(&photoBatch, mediaPhoto, "sendMediaGroup photos")
			}
		} else {
			videoBatch = append(videoBatch, path)
			if len(videoBatch) == 10 {
				flush(&videoBatch, mediaVideo, "sendMediaGroup videos")
			}
		}
	}

	flush(&photoBatch, mediaPhoto, "sendMediaGroup photos")
	flush(&videoBatch, mediaVideo, "sendMediaGroup videos")

	if successCount == 0 {
		loading.delete(ctx)
		h.sendText(ctx, chatID, fmt.Sprintf(messages.StoriesMediaFailedFmt, config.BotTag))
		h.record(from, sourceURL, "story", false)
		return false
	}

	loading.delete(ctx)
	h.record(from, sourceURL, "story", true)
	return true
}

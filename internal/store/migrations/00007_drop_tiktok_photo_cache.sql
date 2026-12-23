-- +goose Up
DELETE FROM post_cache WHERE post_url LIKE '%tiktok.com/%/photo/%';
DELETE FROM media_cache WHERE post_url LIKE '%tiktok.com/%/photo/%';

-- +goose Down
SELECT 1;

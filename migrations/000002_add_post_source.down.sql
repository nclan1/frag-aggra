DROP INDEX idx_posts_subreddit;
ALTER TABLE posts DROP COLUMN body;
ALTER TABLE posts DROP COLUMN title;
ALTER TABLE posts DROP COLUMN subreddit;

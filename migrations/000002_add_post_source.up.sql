-- Legacy posts deliberately stay unclassified: fragranceswap historically
-- contained both bottles and decants, so assigning them all to bottles is wrong.
ALTER TABLE posts ADD COLUMN subreddit TEXT
    CHECK (subreddit IN ('fragranceswap', 'decantswap'));
ALTER TABLE posts ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE posts ADD COLUMN body TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_posts_subreddit ON posts(subreddit);

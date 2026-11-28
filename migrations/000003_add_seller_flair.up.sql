-- A per-post snapshot of the seller's community flair at collection time.
-- NULL counts mean unavailable/unrecognized, not zero transactions.
ALTER TABLE posts ADD COLUMN seller_flair TEXT;
ALTER TABLE posts ADD COLUMN seller_sales INTEGER CHECK (seller_sales >= 0);
ALTER TABLE posts ADD COLUMN seller_buys INTEGER CHECK (seller_buys >= 0);
ALTER TABLE posts ADD COLUMN seller_legacy INTEGER CHECK (seller_legacy >= 0);

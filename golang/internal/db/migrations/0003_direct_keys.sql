-- +goose Up
-- Introduce business-decoupled obj_gc_queue and unindexed immutable *_key asset
-- columns alongside legacy *_hash columns so Go data migration can copy existing
-- S3 CAS blobs before 0004 drops CAS tables/columns (DESIGN_v2 §3.1, §6.1).

CREATE TABLE IF NOT EXISTS obj_gc_queue (
    target       VARCHAR(255) NOT NULL COMMENT '待删对象 Key 或目录前缀',
    is_prefix    TINYINT(1)   NOT NULL DEFAULT 0,
    review_after DATETIME(3)  NOT NULL,
    PRIMARY KEY (target),
    KEY idx_review_after (review_after)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

ALTER TABLE creator
    ADD COLUMN avatar_key VARCHAR(255) NOT NULL DEFAULT '' AFTER name;

ALTER TABLE video_item
    ADD COLUMN video_key   VARCHAR(255) NOT NULL DEFAULT '' AFTER video_hash,
    ADD COLUMN audio_key   VARCHAR(255) NOT NULL DEFAULT '' AFTER video_key,
    ADD COLUMN cover_key   VARCHAR(255) NOT NULL DEFAULT '' AFTER audio_key,
    ADD COLUMN cc_key      VARCHAR(255) NOT NULL DEFAULT '' AFTER cover_key,
    ADD COLUMN asr_key     VARCHAR(255) NOT NULL DEFAULT '' AFTER cc_key,
    ADD COLUMN sprite_key  VARCHAR(255) NOT NULL DEFAULT '' AFTER asr_key,
    ADD COLUMN summary_key VARCHAR(255) NOT NULL DEFAULT '' AFTER sprite_key;

-- +goose Down
ALTER TABLE video_item
    DROP COLUMN summary_key,
    DROP COLUMN sprite_key,
    DROP COLUMN asr_key,
    DROP COLUMN cc_key,
    DROP COLUMN cover_key,
    DROP COLUMN audio_key,
    DROP COLUMN video_key;

ALTER TABLE creator
    DROP COLUMN avatar_key;

DROP TABLE IF EXISTS obj_gc_queue;

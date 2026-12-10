-- +goose Up
-- Drop global CAS tables, legacy *_hash columns & secondary indexes, and promote
-- video_item.video_hash to UNIQUE KEY uk_video_hash for FILE_UPLOAD deduplication
-- (DESIGN_v2 §3.1, §3.2, §6.1).

ALTER TABLE creator
    DROP KEY idx_avatar_hash,
    DROP COLUMN avatar_hash;

ALTER TABLE video_item
    DROP KEY idx_video_hash,
    DROP KEY idx_audio_hash,
    DROP KEY idx_cover_hash,
    DROP KEY idx_cc_hash,
    DROP KEY idx_asr_hash,
    DROP KEY idx_sprite_hash,
    DROP KEY idx_summary_hash,
    DROP COLUMN audio_hash,
    DROP COLUMN cover_hash,
    DROP COLUMN cc_hash,
    DROP COLUMN asr_hash,
    DROP COLUMN sprite_hash,
    DROP COLUMN summary_hash,
    ADD UNIQUE KEY uk_video_hash (video_hash);

DROP TABLE IF EXISTS cas_gc_queue;
DROP TABLE IF EXISTS cas_blob;

-- +goose Down
CREATE TABLE IF NOT EXISTS cas_blob (
    sha256     BINARY(32)      NOT NULL,
    size_bytes BIGINT UNSIGNED NOT NULL,
    created_at DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (sha256)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS cas_gc_queue (
    sha256       BINARY(32)  NOT NULL,
    review_after DATETIME(3) NOT NULL,
    PRIMARY KEY (sha256),
    KEY idx_review_after (review_after)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

ALTER TABLE video_item
    DROP KEY uk_video_hash,
    ADD COLUMN audio_hash   BINARY(32) NULL AFTER video_hash,
    ADD COLUMN cover_hash   BINARY(32) NULL AFTER audio_hash,
    ADD COLUMN cc_hash      BINARY(32) NULL AFTER cover_hash,
    ADD COLUMN asr_hash     BINARY(32) NULL AFTER cc_hash,
    ADD COLUMN sprite_hash  BINARY(32) NULL AFTER asr_hash,
    ADD COLUMN summary_hash BINARY(32) NULL AFTER sprite_hash,
    ADD KEY idx_video_hash (video_hash),
    ADD KEY idx_audio_hash (audio_hash),
    ADD KEY idx_cover_hash (cover_hash),
    ADD KEY idx_cc_hash (cc_hash),
    ADD KEY idx_asr_hash (asr_hash),
    ADD KEY idx_sprite_hash (sprite_hash),
    ADD KEY idx_summary_hash (summary_hash);

ALTER TABLE creator
    ADD COLUMN avatar_hash BINARY(32) NULL AFTER name,
    ADD KEY idx_avatar_hash (avatar_hash);

-- +goose Up
-- Global SHA-256 CAS, event-driven online GC queue, and explicit track statuses
-- replacing legacy per-row *_ver / *_key columns (docs/plans/DESIGN_v2.md §6.1).

CREATE TABLE IF NOT EXISTS cas_blob (
    sha256     BINARY(32)      NOT NULL COMMENT 'SHA-256 原始32字节摘要',
    size_bytes BIGINT UNSIGNED NOT NULL COMMENT '对象字节数',
    created_at DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (sha256)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS cas_gc_queue (
    sha256       BINARY(32)  NOT NULL,
    review_after DATETIME(3) NOT NULL,
    PRIMARY KEY (sha256),
    KEY idx_review_after (review_after)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

ALTER TABLE creator
    DROP COLUMN avatar_key,
    ADD COLUMN avatar_hash BINARY(32) NULL COMMENT 'CAS 头像 SHA-256 -> blobs/xx/{hex}' AFTER name,
    ADD KEY idx_avatar_hash (avatar_hash);

ALTER TABLE video_item
    DROP COLUMN cover_key,
    DROP COLUMN media_ver,
    DROP COLUMN cc_ver,
    DROP COLUMN asr_ver,
    DROP COLUMN visual_ver,
    DROP COLUMN summary_ver,
    ADD COLUMN media_status   VARCHAR(16) NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY' AFTER source_url,
    ADD COLUMN cc_status      VARCHAR(16) NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY' AFTER media_status,
    ADD COLUMN asr_status     VARCHAR(16) NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY' AFTER cc_status,
    ADD COLUMN visual_status  VARCHAR(16) NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY' AFTER asr_status,
    ADD COLUMN summary_status VARCHAR(16) NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY' AFTER visual_status,
    ADD COLUMN video_hash     BINARY(32)  NULL AFTER summary_status,
    ADD COLUMN audio_hash     BINARY(32)  NULL AFTER video_hash,
    ADD COLUMN cover_hash     BINARY(32)  NULL AFTER audio_hash,
    ADD COLUMN cc_hash        BINARY(32)  NULL AFTER cover_hash,
    ADD COLUMN asr_hash       BINARY(32)  NULL AFTER cc_hash,
    ADD COLUMN summary_hash   BINARY(32)  NULL AFTER asr_hash,
    ADD KEY idx_video_hash (video_hash),
    ADD KEY idx_audio_hash (audio_hash),
    ADD KEY idx_cover_hash (cover_hash),
    ADD KEY idx_cc_hash (cc_hash),
    ADD KEY idx_asr_hash (asr_hash),
    ADD KEY idx_summary_hash (summary_hash);

UPDATE video_item SET norm_version = 0, visual_model = '' WHERE video_hash IS NULL;

DELETE FROM video_task WHERE task_type IN ('FRAMES', 'INDEX');

UPDATE video_task t
JOIN video_item v ON v.id = t.video_item_id
SET t.task_type = IF(v.ingest_mode = 'FILE_UPLOAD', 'DEMUX', 'FETCH')
WHERE t.task_type = 'MEDIA';

UPDATE video_task vt
LEFT JOIN video_task up
  ON up.group_id = vt.group_id AND up.task_type IN ('FETCH', 'DEMUX')
SET vt.status = 'PENDING'
WHERE vt.task_type = 'VISUAL'
  AND vt.status = 'WAITING'
  AND (up.id IS NULL OR up.status = 'DONE');

ALTER TABLE video_task
    MODIFY COLUMN id        BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '工单主键(兼作 Master 收尾 Fencing Token)',
    MODIFY COLUMN task_type VARCHAR(16)     NOT NULL COMMENT 'FETCH | DEMUX | ASR | VISUAL | SUMMARY';

-- +goose Down
UPDATE video_task SET task_type = 'MEDIA' WHERE task_type IN ('FETCH', 'DEMUX');
ALTER TABLE video_item
    DROP KEY idx_video_hash,
    DROP KEY idx_audio_hash,
    DROP KEY idx_cover_hash,
    DROP KEY idx_cc_hash,
    DROP KEY idx_asr_hash,
    DROP KEY idx_summary_hash,
    DROP COLUMN media_status,
    DROP COLUMN cc_status,
    DROP COLUMN asr_status,
    DROP COLUMN visual_status,
    DROP COLUMN summary_status,
    DROP COLUMN video_hash,
    DROP COLUMN audio_hash,
    DROP COLUMN cover_hash,
    DROP COLUMN cc_hash,
    DROP COLUMN asr_hash,
    DROP COLUMN summary_hash,
    ADD COLUMN cover_key   VARCHAR(255)    NOT NULL DEFAULT '' AFTER pub_time,
    ADD COLUMN media_ver   BIGINT UNSIGNED NULL AFTER source_url,
    ADD COLUMN cc_ver      BIGINT UNSIGNED NULL AFTER media_ver,
    ADD COLUMN asr_ver     BIGINT UNSIGNED NULL AFTER cc_ver,
    ADD COLUMN visual_ver  BIGINT UNSIGNED NULL AFTER asr_ver,
    ADD COLUMN summary_ver BIGINT UNSIGNED NULL AFTER visual_ver;

ALTER TABLE creator
    DROP KEY idx_avatar_hash,
    DROP COLUMN avatar_hash,
    ADD COLUMN avatar_key VARCHAR(255) NOT NULL DEFAULT '' AFTER name;

DROP TABLE IF EXISTS cas_gc_queue;
DROP TABLE IF EXISTS cas_blob;

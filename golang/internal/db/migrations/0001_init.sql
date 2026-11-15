-- +goose Up
-- UpSeek baseline schema (docs/plans/DESIGN_v2.md §6.1).

CREATE TABLE IF NOT EXISTS sys_user (
    id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    username      VARCHAR(64)     NOT NULL,
    password_hash VARCHAR(255)    NOT NULL,
    role          VARCHAR(16)     NOT NULL DEFAULT 'MEMBER' COMMENT 'ADMIN | MEMBER | VIEWER',
    status        VARCHAR(16)     NOT NULL DEFAULT 'ACTIVE' COMMENT 'ACTIVE | DISABLED',
    created_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_username (username)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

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

CREATE TABLE IF NOT EXISTS creator (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    platform     VARCHAR(32)     NOT NULL DEFAULT 'other',
    platform_uid VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL,
    name         VARCHAR(128)    NOT NULL,
    avatar_hash  BINARY(32)      NULL     COMMENT 'CAS 头像 SHA-256 -> blobs/xx/{hex}',
    space_url    VARCHAR(512)    NOT NULL DEFAULT '',
    created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_platform_uid (platform, platform_uid),
    KEY idx_avatar_hash (avatar_hash)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS video_item (
    id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    creator_id     BIGINT UNSIGNED NOT NULL,
    source_key     VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL DEFAULT '' COMMENT '平台不透明来源关联键(可重复；本地无源为空)',
    ingest_mode    VARCHAR(16)     NOT NULL DEFAULT 'URL_FETCH' COMMENT 'URL_FETCH | FILE_UPLOAD',
    created_by     BIGINT UNSIGNED NOT NULL DEFAULT 0,
    title          VARCHAR(256)    NOT NULL,
    part_title     VARCHAR(256)    NOT NULL DEFAULT '',
    description    TEXT            NULL,
    tags_json      JSON            NULL,
    duration_sec   INT UNSIGNED    NOT NULL DEFAULT 0,
    pub_time       DATETIME        NULL,
    source_url     VARCHAR(512)    NOT NULL DEFAULT '',
    media_status   VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY',
    cc_status      VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    asr_status     VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    visual_status  VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    summary_status VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    video_hash     BINARY(32)      NULL,
    audio_hash     BINARY(32)      NULL,
    cover_hash     BINARY(32)      NULL,
    cc_hash        BINARY(32)      NULL,
    asr_hash       BINARY(32)      NULL,
    summary_hash   BINARY(32)      NULL,
    norm_version   INT UNSIGNED    NOT NULL DEFAULT 0,
    visual_model   VARCHAR(64)     NOT NULL DEFAULT '',
    created_at     DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at     DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    KEY idx_source_key (source_key, creator_id),
    KEY idx_creator_pub (creator_id, pub_time DESC, id DESC),
    KEY idx_pub_time (pub_time DESC, id DESC),
    KEY idx_video_hash (video_hash),
    KEY idx_audio_hash (audio_hash),
    KEY idx_cover_hash (cover_hash),
    KEY idx_cc_hash (cc_hash),
    KEY idx_asr_hash (asr_hash),
    KEY idx_summary_hash (summary_hash)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS video_task (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '工单主键(兼作 Master 收尾 Fencing Token)',
    video_item_id BIGINT UNSIGNED  NOT NULL,
    task_type     VARCHAR(16)      NOT NULL COMMENT 'FETCH | DEMUX | ASR | VISUAL | SUMMARY',
    group_id      BIGINT UNSIGNED  NOT NULL COMMENT '同批派发组标识(=组内首行 id)',
    status        VARCHAR(16)      NOT NULL COMMENT 'WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED',
    retry_count   TINYINT UNSIGNED NOT NULL DEFAULT 0,
    error_msg     VARCHAR(1024)    NULL,
    payload_json  JSON             NULL     COMMENT '派发参数与运行时模型配置快照',
    created_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    KEY idx_item_type (video_item_id, task_type, id),
    KEY idx_group (group_id, task_type),
    KEY idx_stall (status, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS sys_config (
    cfg_key    VARCHAR(128) NOT NULL,
    cfg_value  JSON         NOT NULL,
    updated_at DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (cfg_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- +goose Down
DROP TABLE IF EXISTS video_task;
DROP TABLE IF EXISTS video_item;
DROP TABLE IF EXISTS creator;
DROP TABLE IF EXISTS cas_gc_queue;
DROP TABLE IF EXISTS cas_blob;
DROP TABLE IF EXISTS sys_config;
DROP TABLE IF EXISTS sys_user;

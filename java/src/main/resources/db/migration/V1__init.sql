-- UpSeek Flyway V1 baseline schema (consolidated from golang migrations 0001..0004).
-- On existing goose-managed databases, spring.flyway.baseline-on-migrate=true
-- baselines at V1 without altering existing tables or data; on empty databases,
-- Flyway executes this script to create the complete schema from scratch.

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

CREATE TABLE IF NOT EXISTS creator (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    platform     VARCHAR(32)     NOT NULL DEFAULT 'other',
    platform_uid VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL,
    name         VARCHAR(128)    NOT NULL,
    avatar_key   VARCHAR(255)    NOT NULL DEFAULT '',
    space_url    VARCHAR(512)    NOT NULL DEFAULT '',
    created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_platform_uid (platform, platform_uid)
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
    sprite_status  VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    visual_status  VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    summary_status VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    video_hash     BINARY(32)      NULL,
    video_key      VARCHAR(255)    NOT NULL DEFAULT '',
    audio_key      VARCHAR(255)    NOT NULL DEFAULT '',
    cover_key      VARCHAR(255)    NOT NULL DEFAULT '',
    cc_key         VARCHAR(255)    NOT NULL DEFAULT '',
    asr_key        VARCHAR(255)    NOT NULL DEFAULT '',
    sprite_key     VARCHAR(255)    NOT NULL DEFAULT '',
    summary_key    VARCHAR(255)    NOT NULL DEFAULT '',
    norm_version   INT UNSIGNED    NOT NULL DEFAULT 0,
    visual_model   VARCHAR(64)     NOT NULL DEFAULT '',
    created_at     DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at     DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    KEY idx_source_key (source_key, creator_id),
    KEY idx_creator_pub (creator_id, pub_time DESC, id DESC),
    KEY idx_pub_time (pub_time DESC, id DESC),
    UNIQUE KEY uk_video_hash (video_hash)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS video_task (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '工单主键(兼作 Master 收尾 Fencing Token)',
    video_item_id BIGINT UNSIGNED  NOT NULL,
    task_type     VARCHAR(16)      NOT NULL COMMENT 'FETCH | DEMUX | ASR | SPRITE | VISUAL | SUMMARY',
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

CREATE TABLE IF NOT EXISTS obj_gc_queue (
    target       VARCHAR(255) NOT NULL COMMENT '待删对象 Key 或目录前缀',
    is_prefix    TINYINT(1)   NOT NULL DEFAULT 0,
    review_after DATETIME(3)  NOT NULL,
    PRIMARY KEY (target),
    KEY idx_review_after (review_after)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

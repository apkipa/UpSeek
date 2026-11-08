-- UpSeek schema (docs/plans/DESIGN_v2.md §6.1). The video_task row id is the product version stamp.
CREATE TABLE IF NOT EXISTS sys_user (
    id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '用户主键',
    username      VARCHAR(64)     NOT NULL COMMENT '登录用户名',
    password_hash VARCHAR(255)    NOT NULL COMMENT 'bcrypt 密码哈希',
    role          VARCHAR(16)     NOT NULL DEFAULT 'MEMBER' COMMENT '角色: ADMIN | MEMBER | VIEWER',
    status        VARCHAR(16)     NOT NULL DEFAULT 'ACTIVE' COMMENT '状态: ACTIVE | DISABLED',
    created_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_username (username)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS creator (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '内部主键',
    platform     VARCHAR(32)     NOT NULL DEFAULT 'other' COMMENT '开放平台标识: bilibili / youtube / douyin / other',
    platform_uid VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL COMMENT '平台侧账号标识(区分大小写)',
    name         VARCHAR(128)    NOT NULL COMMENT '创作者昵称',
    avatar_key   VARCHAR(255)    NOT NULL DEFAULT '' COMMENT 'upseek-perm 头像对象 key',
    space_url    VARCHAR(512)    NOT NULL DEFAULT '' COMMENT '主页链接',
    created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_platform_uid (platform, platform_uid),
    KEY idx_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS video_item (
    id                  BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '分P唯一主键(video_item_id)',
    creator_id          BIGINT UNSIGNED NOT NULL COMMENT '关联 creator.id',
    external_id         VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL COMMENT '外部视频标识: BV号 / YouTube ID / 上传生成标识',
    part_id             VARCHAR(64)  COLLATE utf8mb4_0900_bin NOT NULL COMMENT '分P标识: B站取 cid，无分P平台取 external_id',
    page_no             INT UNSIGNED    NOT NULL DEFAULT 1 COMMENT '分P序号(从1开始)',
    ingest_mode         VARCHAR(16)     NOT NULL DEFAULT 'URL_FETCH' COMMENT '媒体来源: URL_FETCH | FILE_UPLOAD',
    created_by          BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '创建用户 ID',
    title               VARCHAR(256)    NOT NULL COMMENT '视频主标题',
    part_title          VARCHAR(256)    NOT NULL DEFAULT '' COMMENT '当前分P子标题',
    description         TEXT            NULL     COMMENT '视频简介原文',
    duration_sec        INT UNSIGNED    NOT NULL DEFAULT 0 COMMENT '分P时长(秒)',
    pub_time            DATETIME        NULL     COMMENT '视频发布时间',
    cover_key           VARCHAR(255)    NOT NULL DEFAULT '' COMMENT 'upseek-perm 封面对象 key',
    source_url          VARCHAR(512)    NOT NULL DEFAULT '' COMMENT '外部原视频跳转 URL',
    extractor_meta_json JSON            NULL     COMMENT '平台 Extractor 私有元数据',
    media_ver           BIGINT UNSIGNED NULL     COMMENT '媒体流版本戳 -> media/{id}/{audio,video}.m4s',
    cc_ver              BIGINT UNSIGNED NULL     COMMENT 'CC字幕版本戳 -> content/{id}/cc.{ver}.json',
    asr_ver             BIGINT UNSIGNED NULL     COMMENT 'ASR字幕版本戳 -> content/{id}/asr.{ver}.json',
    visual_ver          BIGINT UNSIGNED NULL     COMMENT '视觉向量代次戳(与 Qdrant payload.visual_ver 对齐)',
    summary_ver         BIGINT UNSIGNED NULL     COMMENT 'AI导读版本戳 -> content/{id}/summary.{ver}.json',
    norm_version        INT UNSIGNED    NOT NULL DEFAULT 0 COMMENT '已建字幕索引的归一化规则版本号',
    visual_model        VARCHAR(64)     NOT NULL DEFAULT '' COMMENT '已建视觉向量的模型空间标识',
    created_at          DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at          DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_creator_ext_part (creator_id, external_id, part_id),
    KEY idx_creator_pub (creator_id, pub_time DESC),
    KEY idx_created_by (created_by)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS video_task (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '派发记录主键(即 *_ver 版本戳)',
    video_item_id BIGINT UNSIGNED  NOT NULL COMMENT '关联 video_item.id',
    task_type     VARCHAR(16)      NOT NULL COMMENT 'MEDIA | FRAMES | ASR | INDEX | VISUAL | SUMMARY',
    group_id      BIGINT UNSIGNED  NOT NULL COMMENT '同批派发组标识(=组内首行 id)',
    status        VARCHAR(16)      NOT NULL COMMENT 'WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED',
    retry_count   TINYINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '本行重试次数',
    error_msg     VARCHAR(1024)    NULL COMMENT '最近失败原因',
    payload_json  JSON             NULL COMMENT '阶段断点句柄与执行参数快照',
    created_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    KEY idx_item_type (video_item_id, task_type, id),
    KEY idx_group (group_id),
    KEY idx_stall (status, task_type, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 6. 标签字典：video_item 的标签只存在这里
-- 一个标签一行，同一视频内按 tag_norm 去重；tag_raw 保留展示原样。放在独立的表
-- 而不是 JSON 列，是因为筛选和标签云都需要索引等值/前缀查找，JSON 多值索引给不了。
-- tag_norm 用 _0900_bin：若用表默认的 _ai_ci，比较时会再折一次重音与 ß
-- （Straße 与 STRASSE 成为同一个标签），与写入方 db.InsertVideoTags 的规则冲突。
CREATE TABLE IF NOT EXISTS video_tag (
    video_item_id BIGINT UNSIGNED NOT NULL COMMENT '关联 video_item.id',
    tag_raw       VARCHAR(128)    NOT NULL COMMENT '展示用原始标签',
    tag_norm      VARCHAR(128)    CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin NOT NULL
                                  COMMENT '小写规范形，二进制比较',
    PRIMARY KEY (video_item_id, tag_norm),
    KEY idx_tag_norm (tag_norm, tag_raw)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS sys_config (
    cfg_key    VARCHAR(128) NOT NULL COMMENT '配置键',
    cfg_value  JSON         NOT NULL COMMENT '配置 JSON 值',
    updated_at DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (cfg_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

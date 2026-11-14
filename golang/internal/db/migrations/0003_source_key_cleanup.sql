-- +goose Up
-- Replace leaky (external_id, part_id, page_no) + uk_creator_ext_part with an
-- opaque soft-correlation source_key + canonical source_url, and drop obsolete
-- search.visual.min_score (docs/plans/DESIGN_v2.md §2.2, §5.2, §6.1).

ALTER TABLE video_item
    ADD COLUMN source_key VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL DEFAULT '' COMMENT '平台不透明来源关联键(可重复；本地无源为空)' AFTER creator_id;

UPDATE video_item v
LEFT JOIN creator c ON c.id = v.creator_id
SET v.source_url = CASE
    WHEN v.source_url <> '' THEN v.source_url
    WHEN c.platform = 'bilibili' AND v.external_id REGEXP '^BV[0-9A-Za-z]{10}$' AND v.page_no > 1
        THEN CONCAT('https://www.bilibili.com/video/', v.external_id, '?p=', v.page_no)
    WHEN c.platform = 'bilibili' AND v.external_id REGEXP '^BV[0-9A-Za-z]{10}$'
        THEN CONCAT('https://www.bilibili.com/video/', v.external_id)
    WHEN c.platform = 'youtube' AND v.external_id REGEXP '^[0-9A-Za-z_-]{11}$'
        THEN CONCAT('https://www.youtube.com/watch?v=', v.external_id)
    ELSE v.source_url
END
WHERE v.source_url = '';

UPDATE video_task t
JOIN video_item v ON v.id = t.video_item_id
LEFT JOIN creator c ON c.id = v.creator_id
SET t.payload_json = JSON_OBJECT(
    'platform', COALESCE(c.platform, 'other'),
    'bvid', v.external_id,
    'cid', v.part_id,
    'page_no', v.page_no
)
WHERE t.task_type = 'FETCH' AND t.payload_json IS NULL;

UPDATE video_item
SET source_key = CASE
    WHEN external_id LIKE 'up\_%' OR external_id LIKE 'url\_%' OR external_id = '' THEN ''
    WHEN part_id <> '' AND part_id <> external_id THEN CONCAT(external_id, ':', part_id)
    ELSE external_id
END;

ALTER TABLE video_item
    DROP INDEX uk_creator_ext_part,
    DROP COLUMN external_id,
    DROP COLUMN part_id,
    DROP COLUMN page_no,
    ADD KEY idx_source_key (source_key, creator_id);

DELETE FROM sys_config WHERE cfg_key = 'search.visual.min_score';

-- +goose Down
ALTER TABLE video_item
    ADD COLUMN external_id VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL DEFAULT '' AFTER creator_id,
    ADD COLUMN part_id     VARCHAR(64)  COLLATE utf8mb4_0900_bin NOT NULL DEFAULT '' AFTER external_id,
    ADD COLUMN page_no     INT UNSIGNED NOT NULL DEFAULT 1 AFTER part_id;

UPDATE video_item
SET external_id = IF(source_key <> '', SUBSTRING_INDEX(source_key, ':', 1), CONCAT('up_mig_', id)),
    part_id     = IF(LOCATE(':', source_key) > 0, SUBSTRING_INDEX(source_key, ':', -1), IF(source_key <> '', source_key, CONCAT('up_mig_', id)));

ALTER TABLE video_item
    DROP KEY idx_source_key,
    DROP COLUMN source_key,
    ADD UNIQUE KEY uk_creator_ext_part (creator_id, external_id, part_id);

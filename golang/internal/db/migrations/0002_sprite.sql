-- +goose Up
-- Add independent SPRITE track status and CAS pack hash (DESIGN_v2 §3.2, §4.3, §6.1).

ALTER TABLE video_item
    ADD COLUMN sprite_status VARCHAR(16) NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY' AFTER asr_status,
    ADD COLUMN sprite_hash   BINARY(32)  NULL AFTER asr_hash,
    ADD KEY idx_sprite_hash (sprite_hash);

-- +goose Down
ALTER TABLE video_item
    DROP KEY idx_sprite_hash,
    DROP COLUMN sprite_hash,
    DROP COLUMN sprite_status;

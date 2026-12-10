package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"upseek/internal/blob"
)

func legacyCASKey(raw []byte) string {
	h := blob.EncodeSHA256Hex(raw)
	if h == "" {
		return ""
	}
	return "blobs/" + h[:2] + "/" + h
}

// migrateLegacyCASData runs once between migration 0003 and 0004 on databases
// that already contain pre-refactor CAS rows, copying S3 blobs/xx/{sha256} into
// immutable direct keys and normalizing video_hash uniqueness before 0004 drops
// the legacy *_hash columns and adds uk_video_hash.
func migrateLegacyCASData(ctx context.Context, mig *sql.DB, storage *blob.Client) (bool, error) {
	var hasLegacy bool
	err := mig.QueryRowContext(ctx, `
		SELECT
			EXISTS(SELECT 1 FROM creator WHERE avatar_hash IS NOT NULL AND avatar_key = '') OR
			EXISTS(SELECT 1 FROM video_item WHERE
				video_hash IS NOT NULL OR audio_hash IS NOT NULL OR cover_hash IS NOT NULL OR
				cc_hash IS NOT NULL OR asr_hash IS NOT NULL OR sprite_hash IS NOT NULL OR summary_hash IS NOT NULL
			) OR
			EXISTS(SELECT 1 FROM cas_blob LIMIT 1)
	`).Scan(&hasLegacy)
	if err != nil {
		return false, err
	}
	if !hasLegacy {
		return false, nil
	}
	if storage == nil {
		return false, errors.New("s3 client required to migrate existing CAS objects to direct keys")
	}

	// 1. Migrate creator avatars -> avatars/{id}/avatar_{tok}.webp.
	cRows, err := mig.QueryContext(ctx,
		"SELECT id, avatar_hash FROM creator WHERE avatar_hash IS NOT NULL AND avatar_key = ''")
	if err != nil {
		return false, err
	}
	type creatorMig struct {
		id   uint64
		hash []byte
	}
	var creators []creatorMig
	for cRows.Next() {
		var cm creatorMig
		if err := cRows.Scan(&cm.id, &cm.hash); err != nil {
			_ = cRows.Close()
			return false, err
		}
		creators = append(creators, cm)
	}
	if err := cRows.Err(); err != nil {
		_ = cRows.Close()
		return false, err
	}
	_ = cRows.Close()

	for _, cm := range creators {
		src := legacyCASKey(cm.hash)
		if src == "" {
			continue
		}
		dst := blob.AvatarKey(cm.id, blob.NewToken())
		if cerr := storage.CopyObjectWithMeta(ctx, src, dst, "image/webp", blob.CacheControlImmutable); cerr != nil {
			if blob.IsNotFound(cerr) {
				slog.Warn("legacy creator avatar blob missing during migration, skipping", "creator_id", cm.id, "src", src)
				continue
			}
			return false, fmt.Errorf("copy creator %d avatar: %w", cm.id, cerr)
		}
		if _, err := mig.ExecContext(ctx, "UPDATE creator SET avatar_key = ? WHERE id = ?", dst, cm.id); err != nil {
			return false, err
		}
	}

	// 2. Migrate video_item assets -> videos/{id}/*_{tok}.*.
	vRows, err := mig.QueryContext(ctx, `
		SELECT id, ingest_mode,
		       video_hash, audio_hash, cover_hash, cc_hash, asr_hash, sprite_hash, summary_hash,
		       video_key, audio_key, cover_key, cc_key, asr_key, sprite_key, summary_key
		FROM video_item
	`)
	if err != nil {
		return false, err
	}
	type videoMig struct {
		id         uint64
		ingestMode string
		vHash      []byte
		aHash      []byte
		covHash    []byte
		ccHash     []byte
		asrHash    []byte
		sprHash    []byte
		sumHash    []byte
		vKey       string
		aKey       string
		covKey     string
		ccKey      string
		asrKey     string
		sprKey     string
		sumKey     string
	}
	var videos []videoMig
	for vRows.Next() {
		var vm videoMig
		if err := vRows.Scan(
			&vm.id, &vm.ingestMode,
			&vm.vHash, &vm.aHash, &vm.covHash, &vm.ccHash, &vm.asrHash, &vm.sprHash, &vm.sumHash,
			&vm.vKey, &vm.aKey, &vm.covKey, &vm.ccKey, &vm.asrKey, &vm.sprKey, &vm.sumKey,
		); err != nil {
			_ = vRows.Close()
			return false, err
		}
		videos = append(videos, vm)
	}
	if err := vRows.Err(); err != nil {
		_ = vRows.Close()
		return false, err
	}
	_ = vRows.Close()

	copyAsset := func(vid uint64, curKey string, rawHash []byte, kind, ext, contentType, cacheControl string) (string, error) {
		if curKey != "" {
			return curKey, nil
		}
		src := legacyCASKey(rawHash)
		if src == "" {
			return "", nil
		}
		dst := blob.VideoAssetKey(vid, kind, blob.NewToken(), ext)
		if cerr := storage.CopyObjectWithMeta(ctx, src, dst, contentType, cacheControl); cerr != nil {
			if blob.IsNotFound(cerr) {
				slog.Warn("legacy video asset blob missing during migration, skipping", "video_id", vid, "kind", kind, "src", src)
				return "", nil
			}
			return "", fmt.Errorf("copy video %d %s: %w", vid, kind, cerr)
		}
		return dst, nil
	}

	for _, vm := range videos {
		vidExt := "m4s"
		audExt := "m4s"
		if vm.ingestMode == "FILE_UPLOAD" {
			vidExt = "mp4"
			audExt = "mka"
		}
		vKey, err := copyAsset(vm.id, vm.vKey, vm.vHash, "video", vidExt, "", "")
		if err != nil {
			return false, err
		}
		aKey, err := copyAsset(vm.id, vm.aKey, vm.aHash, "audio", audExt, "", "")
		if err != nil {
			return false, err
		}
		covKey, err := copyAsset(vm.id, vm.covKey, vm.covHash, "cover", "webp", "image/webp", blob.CacheControlImmutable)
		if err != nil {
			return false, err
		}
		ccKey, err := copyAsset(vm.id, vm.ccKey, vm.ccHash, "cc", "json", "application/json", "")
		if err != nil {
			return false, err
		}
		asrKey, err := copyAsset(vm.id, vm.asrKey, vm.asrHash, "asr", "json", "application/json", "")
		if err != nil {
			return false, err
		}
		sprKey, err := copyAsset(vm.id, vm.sprKey, vm.sprHash, "sprite", "pack", "application/octet-stream", blob.CacheControlImmutable)
		if err != nil {
			return false, err
		}

		sumKey := vm.sumKey
		if sumKey == "" {
			if src := legacyCASKey(vm.sumHash); src != "" {
				rawSum, gerr := storage.GetBytes(ctx, src)
				if gerr != nil {
					if !blob.IsNotFound(gerr) {
						return false, fmt.Errorf("read video %d summary: %w", vm.id, gerr)
					}
					slog.Warn("legacy summary blob missing during migration, skipping", "video_id", vm.id, "src", src)
				} else {
					rewritten := rewriteLegacySummaryProvenance(rawSum, vm.asrHash, asrKey, vm.ccHash, ccKey)
					dst := blob.VideoAssetKey(vm.id, "summary", blob.NewToken(), "json")
					if perr := storage.PutBytes(ctx, dst, rewritten, "application/json"); perr != nil {
						return false, fmt.Errorf("write video %d migrated summary: %w", vm.id, perr)
					}
					sumKey = dst
				}
			}
		}

		if _, err := mig.ExecContext(ctx, `
			UPDATE video_item
			SET video_key = ?, audio_key = ?, cover_key = ?, cc_key = ?, asr_key = ?, sprite_key = ?, summary_key = ?
			WHERE id = ?`,
			vKey, aKey, covKey, ccKey, asrKey, sprKey, sumKey, vm.id,
		); err != nil {
			return false, err
		}
	}

	// 3. Enforce DESIGN_v2 §3.2 invariant before adding UNIQUE KEY uk_video_hash:
	//    URL_FETCH rows always keep video_hash = NULL, and any legacy duplicate
	//    FILE_UPLOAD rows retain video_hash on the earliest record only.
	if _, err := mig.ExecContext(ctx,
		"UPDATE video_item SET video_hash = NULL WHERE ingest_mode <> 'FILE_UPLOAD'"); err != nil {
		return false, err
	}
	if _, err := mig.ExecContext(ctx, `
		UPDATE video_item v
		JOIN (
			SELECT video_hash, MIN(id) AS keep_id
			FROM video_item
			WHERE video_hash IS NOT NULL
			GROUP BY video_hash
			HAVING COUNT(*) > 1
		) d ON v.video_hash = d.video_hash AND v.id <> d.keep_id
		SET v.video_hash = NULL
	`); err != nil {
		return false, err
	}

	slog.Info("migrated legacy CAS assets to immutable direct keys", "creators", len(creators), "videos", len(videos))
	return true, nil
}

func rewriteLegacySummaryProvenance(raw []byte, asrHash []byte, asrKey string, ccHash []byte, ccKey string) []byte {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	if _, hasNew := m["src_asr_key"]; !hasNew {
		srcASR, _ := m["src_asr_hash"].(string)
		delete(m, "src_asr_hash")
		if srcASR != "" && srcASR == blob.EncodeSHA256Hex(asrHash) {
			m["src_asr_key"] = asrKey
		} else if srcASR == "" {
			m["src_asr_key"] = ""
		} else {
			m["src_asr_key"] = "stale:" + srcASR
		}
	}
	if _, hasNew := m["src_cc_key"]; !hasNew {
		srcCC, _ := m["src_cc_hash"].(string)
		delete(m, "src_cc_hash")
		if srcCC != "" && srcCC == blob.EncodeSHA256Hex(ccHash) {
			m["src_cc_key"] = ccKey
		} else if srcCC == "" {
			m["src_cc_key"] = ""
		} else {
			m["src_cc_key"] = "stale:" + srcCC
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

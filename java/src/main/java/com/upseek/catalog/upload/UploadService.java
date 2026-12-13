package com.upseek.catalog.upload;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.core.UrlRules;
import com.upseek.core.UrlRules.ParsedIds;
import com.upseek.dal.entity.VideoItemEntity;
import com.upseek.dal.mapper.VideoItemMapper;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.ExistingVideoHashRow;
import com.upseek.pipeline.orchestrator.OrchestratorService;
import com.upseek.pipeline.task.SseEventBus;
import com.upseek.pipeline.task.TaskConstants;
import com.upseek.pipeline.task.TaskDag;
import com.upseek.pipeline.task.TaskDag.CreatedGroup;
import com.upseek.search.EsIndexService;
import com.upseek.search.SearchModels.VideoMetaIndexInfo;
import com.upseek.storage.NotStagedException;
import com.upseek.storage.ObjGcService;
import com.upseek.storage.ObjectKeys;
import com.upseek.storage.S3StorageService;
import com.upseek.storage.S3StorageService.ObjectDigest;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.TimeUnit;
import org.redisson.api.RLock;
import org.redisson.api.RedissonClient;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionTemplate;
import software.amazon.awssdk.services.s3.model.CompletedPart;
import software.amazon.awssdk.services.s3.model.Part;

/**
 * Decoupled direct-to-S3 multipart upload state machine (DESIGN_v2 §3.1, §3.3, §6.4):
 * - Redisson {@link RLock} Watchdog for safe long-running SHA-256 verification & completion
 * - 128-part batch SigV4 presigning with signed {@code Content-Length}
 * - 20h absolute session lifetime strictly below S3's 24h AbortIncompleteMultipartUpload rule
 * - Zero direct S3 deletions (all unreferenced objects reclaimed via {@link ObjGcService})
 */
@Service
public class UploadService {

    public static final long UPLOAD_PART_SIZE = 8L << 20; // 8 MiB
    public static final long MAX_UPLOAD_TOTAL_SIZE = 32L << 30; // 32 GiB
    public static final int MAX_PRESIGN_BATCH = 128;
    public static final Duration UPLOAD_SESSION_TTL = Duration.ofHours(12);
    public static final Duration UPLOAD_MAX_LIFETIME = Duration.ofHours(20);
    public static final Duration UPLOAD_COMPLETED_TTL = Duration.ofHours(1);
    public static final Duration PRESIGN_UPLOAD_PART_TTL = Duration.ofMinutes(15);

    private static final Logger log = LoggerFactory.getLogger(UploadService.class);

    public record UploadSession(
            String sessionId,
            long userId,
            long creatorId,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String sourceUrl,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String filename,
            String objectKey,
            String fileSha256,
            long totalSize,
            long partSize,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String s3UploadId,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long createdAt,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long completedVideoId,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long completedGroupId,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) Map<String, Long> completedTasks) {

        UploadSession withCreatorAndSource(long newCreatorId, String newSourceUrl, String newS3UploadId) {
            return new UploadSession(
                    sessionId,
                    userId,
                    newCreatorId,
                    newSourceUrl,
                    filename,
                    objectKey,
                    fileSha256,
                    totalSize,
                    partSize,
                    newS3UploadId,
                    createdAt,
                    completedVideoId,
                    completedGroupId,
                    completedTasks);
        }

        UploadSession withCompleted(long videoId, long groupId, Map<String, Long> tasks) {
            return new UploadSession(
                    sessionId,
                    userId,
                    creatorId,
                    sourceUrl,
                    filename,
                    objectKey,
                    fileSha256,
                    totalSize,
                    partSize,
                    "",
                    createdAt,
                    videoId,
                    groupId,
                    tasks);
        }
    }

    public record ExistingVideoHint(long id, String title, long creatorId, String creatorName) {}

    public record UploadInitRequest(
            long creatorId,
            String sourceUrl,
            String filename,
            String fileSha256,
            long totalSize,
            String resumeSessionId) {}

    public record UploadSignPartsRequest(List<Integer> parts) {}

    public record UploadCompleteRequest(
            long creatorId,
            String title,
            String partTitle,
            String description,
            List<String> tags,
            String sourceUrl) {}

    public record UploadCompleteOutcome(boolean duplicate, Map<String, Object> body) {}

    private final VideoItemMapper videoMapper;
    private final CreatorRepository creatorRepo;
    private final VideoRepository videoRepo;
    private final TransactionTemplate txTemplate;
    private final StringRedisTemplate coreRedis;
    private final RedissonClient redisson;
    private final S3StorageService storage;
    private final ObjGcService objGc;
    private final TaskDag taskDag;
    private final OrchestratorService orchestrator;
    private final EsIndexService esIndex;
    private final SseEventBus sseBus;
    private final ObjectMapper mapper;

    public UploadService(
            VideoItemMapper videoMapper,
            CreatorRepository creatorRepo,
            VideoRepository videoRepo,
            TransactionTemplate txTemplate,
            @Qualifier("coreRedisTemplate") StringRedisTemplate coreRedis,
            RedissonClient redisson,
            S3StorageService storage,
            ObjGcService objGc,
            TaskDag taskDag,
            OrchestratorService orchestrator,
            EsIndexService esIndex,
            SseEventBus sseBus,
            ObjectMapper mapper) {
        this.videoMapper = videoMapper;
        this.creatorRepo = creatorRepo;
        this.videoRepo = videoRepo;
        this.txTemplate = txTemplate;
        this.coreRedis = coreRedis;
        this.redisson = redisson;
        this.storage = storage;
        this.objGc = objGc;
        this.taskDag = taskDag;
        this.orchestrator = orchestrator;
        this.esIndex = esIndex;
        this.sseBus = sseBus;
        this.mapper = mapper;
    }

    public Map<String, Object> uploadInit(long userId, UploadInitRequest req) {
        if (req == null || req.totalSize() <= 0) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (req.totalSize() > MAX_UPLOAD_TOTAL_SIZE) {
            throw new ApiException(413, "file_too_large");
        }
        if (req.creatorId() <= 0) {
            throw new ApiException(400, "creator_required");
        }
        String normSha = ObjectKeys.normalizeSha256Hex(req.fileSha256());
        if (normSha == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }

        SourceValidation sv = validateUploadSource(req.creatorId(), req.sourceUrl());
        if (!sv.sourceKey().isEmpty()) {
            Long existingSourceId = videoMapper.findIdByCreatorSource(req.creatorId(), sv.sourceKey());
            if (existingSourceId != null && existingSourceId > 0) {
                throw new ApiException(
                        409, ErrorCodes.ALREADY_EXISTS, Map.of("existing_video_id", existingSourceId));
            }
        }

        byte[] rawHash = ObjectKeys.decodeSha256Hex(normSha);
        ExistingVideoHint existingVid = findExistingVideoByHash(rawHash);
        String resumeId = req.resumeSessionId() == null ? "" : req.resumeSessionId().trim();
        if (existingVid != null) {
            if (isValidSessionId(resumeId)) {
                tryDiscardSession(resumeId, userId);
            }
            throw new ApiException(
                    409,
                    ErrorCodes.ALREADY_EXISTS,
                    Map.of("existing_video_id", existingVid.id(), "existing_video", existingVid));
        }

        Instant now = Instant.now();
        if (isValidSessionId(resumeId)) {
            RLock lock = redisson.getLock(uploadCompletingKey(resumeId));
            boolean locked = tryAcquireWatchdog(lock);
            if (locked) {
                try {
                    UploadSession prev = loadSession(resumeId);
                    if (prev != null
                            && prev.userId() == userId
                            && prev.completedVideoId() == 0
                            && prev.objectKey() != null
                            && !prev.objectKey().isEmpty()
                            && normSha.equals(prev.fileSha256())
                            && prev.totalSize() == req.totalSize()) {
                        long partLimit = prev.partSize() > 0 ? prev.partSize() : UPLOAD_PART_SIZE;
                        if (prev.s3UploadId() != null && !prev.s3UploadId().isEmpty()) {
                            Duration remTtl = sessionRemainingTtl(prev.createdAt(), now);
                            if (!remTtl.isZero() && !remTtl.isNegative()) {
                                try {
                                    List<Part> parts = storage.listParts(prev.objectKey(), prev.s3UploadId());
                                    objGc.extendStaged(ObjGcService.STAGE_GRACE, prev.objectKey());
                                    UploadSession updated = prev.withCreatorAndSource(
                                            req.creatorId(), sv.canonicalUrl(), prev.s3UploadId());
                                    saveSession(updated, remTtl);
                                    List<Integer> missing = missingParts(updated.totalSize(), partLimit, parts);
                                    Map<Integer, String> partUrls = signPartUrls(
                                            updated.objectKey(), updated.s3UploadId(), updated.totalSize(), partLimit, missing, now);
                                    return initResponse(updated.sessionId(), partLimit, updated.totalSize(), missing, partUrls);
                                } catch (Exception ignored) {
                                    // fall through to head check / discard
                                }
                            }
                            if (headMatchesSize(prev.objectKey(), prev.totalSize())) {
                                objGc.extendStaged(ObjGcService.STAGE_GRACE, prev.objectKey());
                                UploadSession updated = prev.withCreatorAndSource(req.creatorId(), sv.canonicalUrl(), "");
                                saveSession(updated, UPLOAD_SESSION_TTL);
                                return initResponse(
                                        updated.sessionId(), partLimit, updated.totalSize(), List.of(), Map.of());
                            }
                            discardSessionLocked(prev);
                        } else {
                            if (headMatchesSize(prev.objectKey(), prev.totalSize())) {
                                objGc.extendStaged(ObjGcService.STAGE_GRACE, prev.objectKey());
                                UploadSession updated = prev.withCreatorAndSource(req.creatorId(), sv.canonicalUrl(), "");
                                saveSession(updated, UPLOAD_SESSION_TTL);
                                return initResponse(
                                        updated.sessionId(), partLimit, updated.totalSize(), List.of(), Map.of());
                            }
                            discardSessionLocked(prev);
                        }
                    }
                } finally {
                    safeUnlock(lock);
                }
            }
        }

        String sessionId = "u_" + UUID.randomUUID();
        String ext = ObjectKeys.extFromFilename(req.filename(), "mp4");
        String objectKey = ObjectKeys.uploadKey(ext);
        objGc.stage(ObjGcService.STAGE_GRACE, objectKey);

        String s3UploadId;
        try {
            s3UploadId = storage.createMultipart(objectKey, "application/octet-stream");
        } catch (Exception e) {
            objGc.expedite(objectKey);
            throw new ApiException(502, ErrorCodes.STORAGE_ERROR, e);
        }

        UploadSession us = new UploadSession(
                sessionId,
                userId,
                req.creatorId(),
                sv.canonicalUrl(),
                req.filename() == null ? "" : req.filename().trim(),
                objectKey,
                normSha,
                req.totalSize(),
                UPLOAD_PART_SIZE,
                s3UploadId,
                now.getEpochSecond(),
                0L,
                0L,
                null);
        try {
            saveSession(us, UPLOAD_SESSION_TTL);
        } catch (Exception e) {
            try {
                storage.abortMultipart(objectKey, s3UploadId);
            } catch (Exception ignored) {
                // best effort
            }
            objGc.expedite(objectKey);
            throw new ApiException(500, ErrorCodes.DB_ERROR, e);
        }

        List<Integer> missing = missingParts(us.totalSize(), us.partSize(), List.of());
        Map<Integer, String> partUrls =
                signPartUrls(us.objectKey(), us.s3UploadId(), us.totalSize(), us.partSize(), missing, now);
        return initResponse(us.sessionId(), us.partSize(), us.totalSize(), missing, partUrls);
    }

    public Map<String, Object> uploadSignParts(long userId, String sessionId, UploadSignPartsRequest req) {
        if (!isValidSessionId(sessionId)) {
            throw new ApiException(400, "invalid_session_id");
        }
        List<Integer> reqParts = (req == null || req.parts() == null) ? List.of() : req.parts();
        if (reqParts.size() > MAX_PRESIGN_BATCH) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        UploadSession us = loadSession(sessionId);
        if (us == null) {
            throw new ApiException(404, ErrorCodes.UPLOAD_SESSION_NOT_FOUND);
        }
        if (us.userId() != userId) {
            throw new ApiException(403, ErrorCodes.FORBIDDEN);
        }
        if (us.completedVideoId() != 0
                || us.s3UploadId() == null
                || us.s3UploadId().isEmpty()
                || us.objectKey() == null
                || us.objectKey().isEmpty()) {
            throw new ApiException(409, "invalid_state");
        }

        Instant now = Instant.now();
        Duration remTtl = sessionRemainingTtl(us.createdAt(), now);
        if (remTtl.isZero() || remTtl.isNegative()) {
            throw new ApiException(409, ErrorCodes.UPLOAD_SESSION_LOST);
        }
        long partLimit = us.partSize() > 0 ? us.partSize() : UPLOAD_PART_SIZE;
        int maxPart = totalParts(us.totalSize(), partLimit);
        if (maxPart < 1) {
            throw new ApiException(409, "invalid_state");
        }

        List<Integer> targetParts;
        if (reqParts.isEmpty()) {
            try {
                List<Part> parts = storage.listParts(us.objectKey(), us.s3UploadId());
                targetParts = missingParts(us.totalSize(), partLimit, parts);
            } catch (Exception e) {
                throw new ApiException(502, ErrorCodes.STORAGE_ERROR, e);
            }
        } else {
            Set<Integer> unique = new LinkedHashSet<>();
            for (Integer p : reqParts) {
                if (p == null || p < 1 || p > maxPart) {
                    throw new ApiException(400, "invalid_part");
                }
                unique.add(p);
            }
            targetParts = new ArrayList<>(unique);
            Collections.sort(targetParts);
        }

        coreRedis.expire(uploadSessKey(sessionId), remTtl);
        objGc.extendStaged(ObjGcService.STAGE_GRACE, us.objectKey());
        return Map.of("part_urls", signPartUrls(us.objectKey(), us.s3UploadId(), us.totalSize(), partLimit, targetParts, now));
    }

    public Map<String, Object> uploadAbort(long userId, String sessionId) {
        if (!isValidSessionId(sessionId)) {
            throw new ApiException(400, "invalid_session_id");
        }
        RLock lock = redisson.getLock(uploadCompletingKey(sessionId));
        if (!tryAcquireWatchdog(lock)) {
            throw new ApiException(409, ErrorCodes.COMPLETE_IN_PROGRESS);
        }
        try {
            UploadSession us = loadSession(sessionId);
            if (us == null) {
                return Map.of("aborted", true);
            }
            if (us.userId() != userId) {
                throw new ApiException(403, ErrorCodes.FORBIDDEN);
            }
            if (us.completedVideoId() != 0) {
                throw new ApiException(409, "already_completed");
            }
            discardSessionLocked(us);
            return Map.of("aborted", true);
        } finally {
            safeUnlock(lock);
        }
    }

    public UploadCompleteOutcome uploadComplete(
            long userId, String sessionId, UploadCompleteRequest req, boolean hasSourceUrlField) {
        if (!isValidSessionId(sessionId)) {
            throw new ApiException(400, "invalid_session_id");
        }
        if (req == null || req.title() == null || req.title().trim().isEmpty()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }

        UploadSession pre = loadSession(sessionId);
        if (pre == null) {
            throw new ApiException(404, ErrorCodes.UPLOAD_SESSION_NOT_FOUND);
        }
        if (pre.userId() != userId) {
            throw new ApiException(403, ErrorCodes.FORBIDDEN);
        }
        if (pre.completedVideoId() != 0) {
            return duplicateCompleteOutcome(pre);
        }

        RLock lock = redisson.getLock(uploadCompletingKey(sessionId));
        if (!tryAcquireWatchdog(lock)) {
            throw new ApiException(409, ErrorCodes.COMPLETE_IN_PROGRESS);
        }
        try {
            UploadSession us = loadSession(sessionId);
            if (us == null) {
                throw new ApiException(404, ErrorCodes.UPLOAD_SESSION_NOT_FOUND);
            }
            if (us.completedVideoId() != 0) {
                return duplicateCompleteOutcome(us);
            }
            if (us.objectKey() == null || us.objectKey().isEmpty()) {
                throw new ApiException(409, ErrorCodes.UPLOAD_SESSION_LOST);
            }

            long creatorId = req.creatorId() > 0 ? req.creatorId() : us.creatorId();
            if (creatorId <= 0) {
                throw new ApiException(400, "creator_required");
            }
            String rawSourceUrl = hasSourceUrlField ? (req.sourceUrl() == null ? "" : req.sourceUrl()) : us.sourceUrl();
            SourceValidation sv = validateUploadSource(creatorId, rawSourceUrl);

            long partLimit = us.partSize() > 0 ? us.partSize() : UPLOAD_PART_SIZE;
            if (us.s3UploadId() != null && !us.s3UploadId().isEmpty()) {
                boolean listed = false;
                List<Part> parts = null;
                try {
                    parts = storage.listParts(us.objectKey(), us.s3UploadId());
                    listed = true;
                } catch (Exception listErr) {
                    if (!storage.exists(us.objectKey())) {
                        log.warn("upload session lost session_id={} err={}", sessionId, listErr.getMessage());
                        throw new ApiException(409, ErrorCodes.UPLOAD_SESSION_LOST);
                    }
                    us = us.withCreatorAndSource(us.creatorId(), us.sourceUrl(), "");
                    saveSession(us, UPLOAD_SESSION_TTL);
                }
                if (listed) {
                    PartsCheck pc = validateCompletedParts(us.totalSize(), partLimit, parts);
                    if (!pc.ok()) {
                        throw new ApiException(409, "incomplete:" + pc.gotBytes() + "/" + us.totalSize());
                    }
                    try {
                        storage.completeMultipartWithParts(us.objectKey(), us.s3UploadId(), pc.completedParts());
                    } catch (Exception e) {
                        throw new ApiException(502, ErrorCodes.STORAGE_ERROR, e);
                    }
                    us = us.withCreatorAndSource(us.creatorId(), us.sourceUrl(), "");
                    saveSession(us, UPLOAD_SESSION_TTL);
                }
            }

            ObjectDigest digest;
            try {
                digest = storage.objectSha256(us.objectKey());
            } catch (Exception e) {
                if (S3StorageService.isNotFound(e)) {
                    throw new ApiException(409, ErrorCodes.UPLOAD_SESSION_LOST);
                }
                throw new ApiException(502, ErrorCodes.STORAGE_ERROR, e);
            }
            if (digest.sizeBytes() != us.totalSize() || !digest.sha256Hex().equals(us.fileSha256())) {
                objGc.expedite(us.objectKey());
                coreRedis.delete(uploadSessKey(sessionId));
                throw new ApiException(409, ErrorCodes.SHA256_MISMATCH);
            }

            byte[] videoDigest = ObjectKeys.decodeSha256Hex(us.fileSha256());
            String title = req.title().trim();
            String partTitle = req.partTitle() == null ? "" : req.partTitle();
            String description = (req.description() != null && !req.description().isEmpty()) ? req.description() : null;
            List<String> normalizedTags = UrlRules.normalizeTags(req.tags());
            String tagsJson = null;
            if (!normalizedTags.isEmpty()) {
                try {
                    tagsJson = mapper.writeValueAsString(normalizedTags);
                } catch (Exception e) {
                    throw new ApiException(400, "invalid_tags");
                }
            }

            final UploadSession finalUs = us;
            final String finalTagsJson = tagsJson;
            record CommitOutcome(long videoId, CreatedGroup group) {}

            CommitOutcome committed;
            try {
                committed = txTemplate.execute(tx -> {
                    VideoItemEntity v = new VideoItemEntity();
                    v.setCreatorId(creatorId);
                    v.setSourceKey(sv.sourceKey());
                    v.setIngestMode("FILE_UPLOAD");
                    v.setCreatedBy(userId);
                    v.setTitle(title);
                    v.setPartTitle(partTitle);
                    v.setDescription(description);
                    v.setTagsJson(finalTagsJson);
                    v.setDurationSec(0);
                    v.setSourceUrl(sv.canonicalUrl());
                    v.setVideoHash(videoDigest);
                    v.setVideoKey(finalUs.objectKey());
                    v.setAudioKey("");
                    v.setCoverKey("");
                    v.setCcKey("");
                    v.setAsrKey("");
                    v.setSpriteKey("");
                    v.setSummaryKey("");
                    v.setMediaStatus(TaskConstants.TRACK_PENDING);
                    v.setCcStatus(TaskConstants.TRACK_EMPTY);
                    v.setAsrStatus(TaskConstants.TRACK_PENDING);
                    v.setSpriteStatus(TaskConstants.TRACK_PENDING);
                    v.setVisualStatus(TaskConstants.TRACK_PENDING);
                    v.setSummaryStatus(TaskConstants.TRACK_PENDING);
                    v.setNormVersion(0);
                    v.setVisualModel("");
                    videoMapper.insert(v);

                    objGc.disarmStaged(finalUs.objectKey());
                    CreatedGroup cg = taskDag.createGroup(v.getId(), taskDag.demuxDagNodes());
                    return new CommitOutcome(v.getId(), cg);
                });
            } catch (NotStagedException e) {
                log.warn("upload complete aborted: staged object already reaped session_id={} key={}",
                        sessionId, us.objectKey());
                coreRedis.delete(uploadSessKey(sessionId));
                throw new ApiException(409, ErrorCodes.UPLOAD_SESSION_LOST);
            } catch (DuplicateKeyException dup) {
                // 3-branch MySQL 1062 resolution (DESIGN_v2 §3.1)
                Long ownId = videoMapper.findIdByVideoKey(us.objectKey());
                if (ownId != null && ownId > 0) {
                    UploadSession recovered = us.withCompleted(ownId, 0L, null);
                    try {
                        saveSession(recovered, UPLOAD_COMPLETED_TTL);
                    } catch (Exception ignored) {
                        // best effort
                    }
                    Map<String, Object> body = new LinkedHashMap<>();
                    body.put("id", ownId);
                    body.put("video_hash", us.fileSha256());
                    body.put("duplicate", true);
                    return new UploadCompleteOutcome(true, body);
                }
                ExistingVideoHint hashDup = findExistingVideoByHash(videoDigest);
                if (hashDup != null) {
                    objGc.expedite(us.objectKey());
                    coreRedis.delete(uploadSessKey(sessionId));
                    throw new ApiException(
                            409,
                            ErrorCodes.ALREADY_EXISTS,
                            Map.of("existing_video_id", hashDup.id(), "existing_video", hashDup));
                }
                if (!sv.sourceKey().isEmpty()) {
                    Long srcDup = videoMapper.findIdByCreatorSource(creatorId, sv.sourceKey());
                    if (srcDup != null && srcDup > 0) {
                        // Preserve session & object so caller can fix source_url without re-uploading
                        throw new ApiException(
                                409, ErrorCodes.ALREADY_EXISTS, Map.of("existing_video_id", srcDup));
                    }
                }
                objGc.expedite(us.objectKey());
                throw new ApiException(409, ErrorCodes.ALREADY_EXISTS);
            }

            if (committed == null) {
                throw new ApiException(500, ErrorCodes.DB_ERROR);
            }
            UploadSession doneSess = us.withCompleted(
                    committed.videoId(), committed.group().groupId(), committed.group().taskIds());
            try {
                saveSession(doneSess, UPLOAD_COMPLETED_TTL);
            } catch (Exception ignored) {
                // best effort
            }

            try {
                esIndex.indexMeta(
                        committed.videoId(),
                        title,
                        partTitle,
                        sv.canonicalUrl(),
                        normalizedTags,
                        new VideoMetaIndexInfo(creatorId, sv.creatorPlatform(), 0L));
            } catch (Exception e) {
                log.error("index meta after upload complete failed video={} err={}", committed.videoId(), e.getMessage());
            }

            orchestrator.dispatchGroup(committed.group().groupId());
            sseBus.publish(committed.videoId());

            Map<String, Object> body = new LinkedHashMap<>();
            body.put("id", committed.videoId());
            body.put("group_id", committed.group().groupId());
            body.put("tasks", committed.group().taskIds());
            body.put("video_hash", us.fileSha256());
            return new UploadCompleteOutcome(false, body);
        } finally {
            safeUnlock(lock);
        }
    }

    private record SourceValidation(String creatorPlatform, String canonicalUrl, String sourceKey) {}

    private SourceValidation validateUploadSource(long creatorId, String rawSourceUrl) {
        String creatorPlatform = creatorRepo.findPlatformById(creatorId)
                .orElseThrow(() -> new ApiException(404, "creator_not_found"));
        String sourceUrl = rawSourceUrl == null ? "" : rawSourceUrl.trim();
        if (sourceUrl.isEmpty()) {
            return new SourceValidation(creatorPlatform, "", "");
        }
        if (!UrlRules.isHttpUrl(sourceUrl)) {
            throw new ApiException(400, "invalid_url");
        }
        String detected = UrlRules.detectPlatform(sourceUrl);
        if (!detected.isEmpty() && !"other".equals(detected)) {
            ParsedIds ids = UrlRules.analyze(sourceUrl);
            if (ids == null) {
                throw new ApiException(400, "invalid_url");
            }
            if (!creatorPlatform.isEmpty()
                    && !"other".equals(creatorPlatform)
                    && !creatorPlatform.equals(ids.platform())) {
                throw new ApiException(400, "platform_mismatch");
            }
            String canonical = (ids.canonicalUrl() == null || ids.canonicalUrl().isEmpty())
                    ? sourceUrl
                    : ids.canonicalUrl();
            return new SourceValidation(creatorPlatform, canonical, ids.offlineSourceKey());
        }
        if (!creatorPlatform.isEmpty() && !"other".equals(creatorPlatform)) {
            throw new ApiException(400, "platform_mismatch");
        }
        return new SourceValidation(creatorPlatform, sourceUrl, "");
    }

    private ExistingVideoHint findExistingVideoByHash(byte[] rawHash) {
        return videoRepo.findExistingByHash(rawHash)
                .map(r -> new ExistingVideoHint(r.id(), r.title(), r.creatorId(), r.creatorName()))
                .orElse(null);
    }

    private void tryDiscardSession(String sessionId, long userId) {
        RLock lock = redisson.getLock(uploadCompletingKey(sessionId));
        if (!tryAcquireWatchdog(lock)) {
            return;
        }
        try {
            UploadSession prev = loadSession(sessionId);
            if (prev != null && prev.userId() == userId && prev.completedVideoId() == 0) {
                discardSessionLocked(prev);
            }
        } finally {
            safeUnlock(lock);
        }
    }

    private void discardSessionLocked(UploadSession us) {
        if (us == null) {
            return;
        }
        if (us.objectKey() != null && !us.objectKey().isEmpty()) {
            if (us.s3UploadId() != null && !us.s3UploadId().isEmpty()) {
                try {
                    storage.abortMultipart(us.objectKey(), us.s3UploadId());
                } catch (Exception ignored) {
                    // best effort
                }
            }
            objGc.expedite(us.objectKey());
        }
        coreRedis.delete(uploadSessKey(us.sessionId()));
    }

    private boolean headMatchesSize(String key, long expectedSize) {
        try {
            return storage.headSize(key) == expectedSize;
        } catch (Exception e) {
            return false;
        }
    }

    private UploadSession loadSession(String sessionId) {
        String raw = coreRedis.opsForValue().get(uploadSessKey(sessionId));
        if (raw == null || raw.isBlank()) {
            return null;
        }
        try {
            return mapper.readValue(raw, UploadSession.class);
        } catch (Exception e) {
            throw new IllegalStateException("corrupt upload session json", e);
        }
    }

    private void saveSession(UploadSession us, Duration ttl) {
        try {
            coreRedis.opsForValue().set(uploadSessKey(us.sessionId()), mapper.writeValueAsString(us), ttl);
        } catch (Exception e) {
            throw new IllegalStateException("save upload session failed", e);
        }
    }

    private Map<Integer, String> signPartUrls(
            String objectKey, String uploadId, long totalSize, long partSize, List<Integer> partNumbers, Instant now) {
        int limit = Math.min(partNumbers.size(), MAX_PRESIGN_BATCH);
        Map<Integer, String> out = new LinkedHashMap<>(limit);
        if (objectKey == null || objectKey.isEmpty() || uploadId == null || uploadId.isEmpty() || limit <= 0) {
            return out;
        }
        for (int i = 0; i < limit; i++) {
            int p = partNumbers.get(i);
            long sz = partByteSize(totalSize, partSize, p);
            if (p < 1 || sz <= 0) {
                continue;
            }
            String u = storage.presignUploadPart(objectKey, uploadId, p, sz, now, PRESIGN_UPLOAD_PART_TTL);
            if (u != null && !u.isEmpty()) {
                out.put(p, u);
            }
        }
        return out;
    }

    private static Map<String, Object> initResponse(
            String sessionId, long partSize, long totalSize, List<Integer> missing, Map<Integer, String> partUrls) {
        Map<String, Object> out = new LinkedHashMap<>();
        out.put("session_id", sessionId);
        out.put("part_size", partSize);
        out.put("total_size", totalSize);
        out.put("total_parts", totalParts(totalSize, partSize));
        out.put("missing_parts", missing);
        out.put("part_urls", partUrls);
        return out;
    }

    private static UploadCompleteOutcome duplicateCompleteOutcome(UploadSession us) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("id", us.completedVideoId());
        body.put("group_id", us.completedGroupId());
        body.put("tasks", us.completedTasks() == null ? Map.of() : us.completedTasks());
        body.put("video_hash", us.fileSha256());
        body.put("duplicate", true);
        return new UploadCompleteOutcome(true, body);
    }

    public static boolean isValidSessionId(String id) {
        if (id == null || !id.startsWith("u_") || id.length() < 4 || id.length() > 80) {
            return false;
        }
        for (int i = 2; i < id.length(); i++) {
            char ch = id.charAt(i);
            if (!((ch >= 'a' && ch <= 'z')
                    || (ch >= 'A' && ch <= 'Z')
                    || (ch >= '0' && ch <= '9')
                    || ch == '-'
                    || ch == '_')) {
                return false;
            }
        }
        return true;
    }

    public static Duration sessionRemainingTtl(long createdAtEpochSec, Instant now) {
        if (createdAtEpochSec <= 0) {
            return UPLOAD_SESSION_TTL;
        }
        Duration rem = Duration.between(now, Instant.ofEpochSecond(createdAtEpochSec).plus(UPLOAD_MAX_LIFETIME));
        if (rem.isNegative() || rem.isZero()) {
            return Duration.ZERO;
        }
        return rem.compareTo(UPLOAD_SESSION_TTL) > 0 ? UPLOAD_SESSION_TTL : rem;
    }

    public static int totalParts(long total, long partSize) {
        if (total <= 0 || partSize <= 0) {
            return 0;
        }
        long n = total / partSize;
        if (total % partSize != 0) {
            n++;
        }
        return (int) n;
    }

    public static long partByteSize(long total, long partSize, int partNumber) {
        if (total <= 0 || partSize <= 0 || partNumber < 1) {
            return 0L;
        }
        long offset = (long) (partNumber - 1) * partSize;
        if (offset >= total) {
            return 0L;
        }
        return Math.min(partSize, total - offset);
    }

    public static List<Integer> missingParts(long total, long partSize, List<Part> have) {
        Set<Integer> valid = new HashSet<>();
        if (have != null) {
            for (Part p : have) {
                if (p.partNumber() == null || p.size() == null) {
                    continue;
                }
                int pn = p.partNumber();
                long want = partByteSize(total, partSize, pn);
                if (want > 0 && p.size() == want) {
                    valid.add(pn);
                }
            }
        }
        int count = totalParts(total, partSize);
        List<Integer> missing = new ArrayList<>(count);
        for (int i = 1; i <= count; i++) {
            if (!valid.contains(i)) {
                missing.add(i);
            }
        }
        return missing;
    }

    public record PartsCheck(List<CompletedPart> completedParts, long gotBytes, boolean ok) {}

    public static PartsCheck validateCompletedParts(long total, long partSize, List<Part> have) {
        int count = totalParts(total, partSize);
        if (count <= 0) {
            return new PartsCheck(List.of(), 0L, false);
        }
        Map<Integer, Part> byNum = new HashMap<>();
        if (have != null) {
            for (Part p : have) {
                if (p.partNumber() != null) {
                    byNum.put(p.partNumber(), p);
                }
            }
        }
        List<CompletedPart> completed = new ArrayList<>(count);
        long gotBytes = 0L;
        boolean allOk = true;
        for (int i = 1; i <= count; i++) {
            Part p = byNum.get(i);
            if (p == null || p.size() == null || p.eTag() == null || p.eTag().isEmpty()) {
                allOk = false;
                continue;
            }
            long want = partByteSize(total, partSize, i);
            gotBytes += p.size();
            if (p.size() != want) {
                allOk = false;
                continue;
            }
            completed.add(CompletedPart.builder().partNumber(i).eTag(p.eTag()).build());
        }
        boolean ok = allOk && completed.size() == count && gotBytes == total;
        return new PartsCheck(ok ? completed : List.of(), gotBytes, ok);
    }

    private static boolean tryAcquireWatchdog(RLock lock) {
        try {
            // leaseTime = -1 activates Redisson Watchdog automatic lease renewal
            return lock.tryLock(0, -1, TimeUnit.MILLISECONDS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            return false;
        }
    }

    private static void safeUnlock(RLock lock) {
        try {
            if (lock.isHeldByCurrentThread()) {
                lock.unlock();
            }
        } catch (Exception ignored) {
            // best effort
        }
    }

    private static String uploadSessKey(String sessionId) {
        return "upseek:upload:sess:" + sessionId;
    }

    private static String uploadCompletingKey(String sessionId) {
        return "upseek:upload:completing:" + sessionId;
    }
}

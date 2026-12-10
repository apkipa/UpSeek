package com.upseek.pipeline.mq;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.upseek.pipeline.task.TaskConstants;
import java.security.SecureRandom;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.List;
import java.util.Map;

/**
 * RocketMQ 5 topics, tags, consumer groups, and JSON wire envelopes shared
 * byte-for-byte between Java Master and Go Compute Workers (DESIGN_v2 §6.3).
 */
public final class MqMessages {

    private MqMessages() {}

    public static final String TOPIC = "UPSEEK_INGEST_TASK";
    public static final String RETRY_TOPIC = "UPSEEK_RETRY_TASK";

    public static final String TAG_FETCH = "FETCH_MEDIA";
    public static final String TAG_DEMUX = "DEMUX_MEDIA";
    public static final String TAG_ASR = "TRANSCRIBE_AUDIO";
    public static final String TAG_SPRITE = "GENERATE_SPRITE";
    public static final String TAG_VISUAL = "EMBED_VISUAL";
    public static final String TAG_SUMMARY = "GENERATE_SUMMARY";
    public static final String TAG_DONE = "TASK_DONE";
    public static final String TAG_EVENT = "TASK_EVENT";

    public static final String GROUP_FETCH = "CG_GO_FETCH";
    public static final String GROUP_DEMUX = "CG_GO_DEMUX";
    public static final String GROUP_ASR = "CG_GO_ASR";
    public static final String GROUP_SPRITE = "CG_GO_SPRITE";
    public static final String GROUP_VISUAL = "CG_GO_VISUAL";
    public static final String GROUP_SUMMARY = "CG_GO_SUMMARY";
    public static final String GROUP_ORCH = "CG_GO_ORCH";
    public static final String GROUP_DLQ = "CG_GO_DLQ";

    private static final SecureRandom RNG = new SecureRandom();
    private static final HexFormat HEX = HexFormat.of();

    public static String tagForType(String taskType) {
        if (taskType == null) {
            return "";
        }
        return switch (taskType) {
            case TaskConstants.TYPE_FETCH -> TAG_FETCH;
            case TaskConstants.TYPE_DEMUX -> TAG_DEMUX;
            case TaskConstants.TYPE_ASR -> TAG_ASR;
            case TaskConstants.TYPE_SPRITE -> TAG_SPRITE;
            case TaskConstants.TYPE_VISUAL -> TAG_VISUAL;
            case TaskConstants.TYPE_SUMMARY -> TAG_SUMMARY;
            default -> "";
        };
    }

    public static List<String> dlqTopics() {
        return List.of(
                "%DLQ%" + GROUP_FETCH,
                "%DLQ%" + GROUP_DEMUX,
                "%DLQ%" + GROUP_ASR,
                "%DLQ%" + GROUP_SPRITE,
                "%DLQ%" + GROUP_VISUAL,
                "%DLQ%" + GROUP_SUMMARY,
                "%DLQ%" + GROUP_ORCH);
    }

    public static String newTraceId() {
        byte[] b = new byte[12];
        RNG.nextBytes(b);
        return HEX.formatHex(b);
    }

    public record ModelSpec(
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String space,
            String driver,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String endpoint,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String credential,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String model,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) int dim,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) int batchSize,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) boolean vision) {}

    public record VisualFramesSpec(double madThreshold, int maxGapSec, double clusterTau) {}

    public record SpriteMasterSpec(int minIntervalSec, int maxSheets) {}

    public record SummarySpriteSpec(int minIntervalSec, int cols, int rows, int maxSheets) {}

    public record OutKeys(
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String video,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String audio,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String cover,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String avatar,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String cc,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String asr,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String sprite,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String summary) {

        public static OutKeys empty() {
            return new OutKeys("", "", "", "", "", "", "", "");
        }

        public List<String> all() {
            String[] raw = {video, audio, cover, avatar, cc, asr, sprite, summary};
            List<String> out = new ArrayList<>(raw.length);
            for (String k : raw) {
                if (k != null && !k.isEmpty()) {
                    out.add(k);
                }
            }
            return out;
        }

        public boolean contains(String key) {
            if (key == null || key.isEmpty()) {
                return false;
            }
            return key.equals(video)
                    || key.equals(audio)
                    || key.equals(cover)
                    || key.equals(avatar)
                    || key.equals(cc)
                    || key.equals(asr)
                    || key.equals(sprite)
                    || key.equals(summary);
        }
    }

    public record WorkMessage(
            String traceId,
            long videoItemId,
            long groupId,
            String taskType,
            long taskId,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long dispatchGen,
            long creatorId,
            String stage,
            int attempt,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String sourceUrl,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String platform,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) Map<String, Object> fetchParams,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String biliSessdata,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String videoKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String audioKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String coverKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ccKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String asrKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String spriteKey,
            @JsonInclude(JsonInclude.Include.NON_NULL) OutKeys out,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String creatorName,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String title,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String partTitle,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String description,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) int durationSec,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long pubTs,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) List<String> hotwords,
            @JsonInclude(JsonInclude.Include.NON_NULL) ModelSpec modelSpec,
            @JsonInclude(JsonInclude.Include.NON_NULL) VisualFramesSpec visualFrames,
            @JsonInclude(JsonInclude.Include.NON_NULL) SpriteMasterSpec spriteSpec,
            @JsonInclude(JsonInclude.Include.NON_NULL) SummarySpriteSpec summarySprite) {}

    public record EventMessage(
            long videoItemId,
            long groupId,
            long taskId,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long dispatchGen,
            String taskType,
            String kind,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) int attempt,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) int pct,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String phase,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String level,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String message) {}

    public record VisualInterval(double startSec, double endSec) {}

    public record VisualClusterPoint(
            String id, float[] vector, int frameCount, double repSec, List<VisualInterval> intervals) {}

    public record DoneResult(
            @JsonInclude(JsonInclude.Include.NON_NULL) Double durationSec,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ownerSpace,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ccState,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String videoKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String audioKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String coverKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String avatarKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ccKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String asrKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String spriteKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String summaryKey,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String visualSpace,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) int visualDim,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String visualTmpKey,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) int visualCount) {

        public static DoneResult empty() {
            return new DoneResult(null, "", "", "", "", "", "", "", "", "", "", "", 0, "", 0);
        }

        public List<String> writtenKeys() {
            String[] raw = {videoKey, audioKey, coverKey, avatarKey, ccKey, asrKey, spriteKey, summaryKey};
            List<String> out = new ArrayList<>(raw.length);
            for (String k : raw) {
                if (k != null && !k.isEmpty()) {
                    out.add(k);
                }
            }
            return out;
        }
    }

    public record DoneMessage(
            long videoItemId,
            long taskId,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long dispatchGen,
            String taskType,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String error,
            @JsonInclude(JsonInclude.Include.NON_NULL) DoneResult result) {

        public DoneResult safeResult() {
            return result == null ? DoneResult.empty() : result;
        }
    }
}

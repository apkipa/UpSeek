package com.upseek.pipeline.task;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.dal.entity.VideoTaskEntity;
import com.upseek.dal.mapper.VideoTaskMapper;
import com.upseek.dal.repo.TaskRepository;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.pipeline.mq.MqMessages.OutKeys;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.SysConfigService;
import java.util.ArrayList;
import java.util.Collection;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.springframework.stereotype.Service;

/**
 * Compute DAG topology, group creation, slot conflict checks, and {@code dispatch_gen}
 * payload helpers matching Go's {@code internal/tasks/model.go} and {@code httpapi/dag.go}.
 */
@Service
public class TaskDag {

    private static final Map<String, List<String>> DAG_CHILDREN = Map.of(
            TaskConstants.TYPE_FETCH, List.of(TaskConstants.TYPE_ASR, TaskConstants.TYPE_SPRITE, TaskConstants.TYPE_VISUAL),
            TaskConstants.TYPE_DEMUX, List.of(TaskConstants.TYPE_ASR, TaskConstants.TYPE_SPRITE, TaskConstants.TYPE_VISUAL),
            TaskConstants.TYPE_ASR, List.of(TaskConstants.TYPE_SUMMARY),
            TaskConstants.TYPE_SPRITE, List.of(TaskConstants.TYPE_SUMMARY));

    private static final Map<String, List<String>> DAG_INPUTS = Map.of(
            TaskConstants.TYPE_ASR, List.of(TaskConstants.TYPE_FETCH, TaskConstants.TYPE_DEMUX),
            TaskConstants.TYPE_SPRITE, List.of(TaskConstants.TYPE_FETCH, TaskConstants.TYPE_DEMUX),
            TaskConstants.TYPE_VISUAL, List.of(TaskConstants.TYPE_FETCH, TaskConstants.TYPE_DEMUX),
            TaskConstants.TYPE_SUMMARY, List.of(TaskConstants.TYPE_ASR, TaskConstants.TYPE_SPRITE));

    public record TaskNode(String type, Object payload, String status) {
        public static TaskNode of(String type) {
            return new TaskNode(type, null, null);
        }

        public static TaskNode of(String type, Object payload) {
            return new TaskNode(type, payload, null);
        }
    }

    public record CreatedGroup(long groupId, Map<String, Long> taskIds) {}

    public record RetryPayload(String cleanedJson, List<String> oldOutKeys, long oldGen) {}

    private final VideoTaskMapper taskMapper;
    private final VideoRepository videoRepo;
    private final TaskRepository taskRepo;
    private final SysConfigService sysConfig;
    private final AiProviderService aiProviders;
    private final ObjectMapper mapper;

    public TaskDag(
            VideoTaskMapper taskMapper,
            VideoRepository videoRepo,
            TaskRepository taskRepo,
            SysConfigService sysConfig,
            AiProviderService aiProviders,
            ObjectMapper mapper) {
        this.taskMapper = taskMapper;
        this.videoRepo = videoRepo;
        this.taskRepo = taskRepo;
        this.sysConfig = sysConfig;
        this.aiProviders = aiProviders;
        this.mapper = mapper;
    }

    public static List<String> childrenOf(String taskType) {
        return DAG_CHILDREN.getOrDefault(taskType, List.of());
    }

    public static List<String> inputsOf(String taskType) {
        return DAG_INPUTS.getOrDefault(taskType, List.of());
    }

    public static List<String> conflictingSlotsFor(String taskType) {
        return switch (taskType) {
            case TaskConstants.TYPE_FETCH, TaskConstants.TYPE_DEMUX -> List.of(
                    TaskConstants.TYPE_FETCH,
                    TaskConstants.TYPE_DEMUX,
                    TaskConstants.TYPE_ASR,
                    TaskConstants.TYPE_SPRITE,
                    TaskConstants.TYPE_VISUAL,
                    TaskConstants.TYPE_SUMMARY);
            case TaskConstants.TYPE_ASR -> List.of(
                    TaskConstants.TYPE_FETCH,
                    TaskConstants.TYPE_DEMUX,
                    TaskConstants.TYPE_ASR,
                    TaskConstants.TYPE_SUMMARY);
            case TaskConstants.TYPE_SPRITE -> List.of(
                    TaskConstants.TYPE_FETCH,
                    TaskConstants.TYPE_DEMUX,
                    TaskConstants.TYPE_SPRITE,
                    TaskConstants.TYPE_SUMMARY);
            case TaskConstants.TYPE_VISUAL -> List.of(
                    TaskConstants.TYPE_FETCH,
                    TaskConstants.TYPE_DEMUX,
                    TaskConstants.TYPE_VISUAL);
            case TaskConstants.TYPE_SUMMARY -> List.of(
                    TaskConstants.TYPE_FETCH,
                    TaskConstants.TYPE_DEMUX,
                    TaskConstants.TYPE_ASR,
                    TaskConstants.TYPE_SPRITE,
                    TaskConstants.TYPE_SUMMARY);
            default -> List.of(taskType);
        };
    }

    public boolean isSummaryAutoEnabled() {
        return sysConfig.getBool("summary.auto", "enabled", false) && aiProviders.isLlmConfigured();
    }

    public List<TaskNode> fetchDagNodes(Object fetchPayload) {
        List<TaskNode> nodes = new ArrayList<>(5);
        nodes.add(TaskNode.of(TaskConstants.TYPE_FETCH, fetchPayload));
        nodes.add(TaskNode.of(TaskConstants.TYPE_ASR));
        nodes.add(TaskNode.of(TaskConstants.TYPE_SPRITE));
        nodes.add(TaskNode.of(TaskConstants.TYPE_VISUAL));
        if (isSummaryAutoEnabled()) {
            nodes.add(TaskNode.of(TaskConstants.TYPE_SUMMARY));
        }
        return nodes;
    }

    public List<TaskNode> demuxDagNodes() {
        List<TaskNode> nodes = new ArrayList<>(5);
        nodes.add(TaskNode.of(TaskConstants.TYPE_DEMUX));
        nodes.add(TaskNode.of(TaskConstants.TYPE_ASR));
        nodes.add(TaskNode.of(TaskConstants.TYPE_SPRITE));
        nodes.add(TaskNode.of(TaskConstants.TYPE_VISUAL));
        if (isSummaryAutoEnabled()) {
            nodes.add(TaskNode.of(TaskConstants.TYPE_SUMMARY));
        }
        return nodes;
    }

    /**
     * Takes the {@code video_item} row lock that serializes all task state decisions.
     * Returns {@code false} if the video row no longer exists.
     */
    public boolean lockVideoIfPresent(long videoId) {
        return videoRepo.lockVideoIfPresent(videoId);
    }

    public void lockVideoOrThrow(long videoId) {
        if (!lockVideoIfPresent(videoId)) {
            throw new ApiException(404, ErrorCodes.NOT_FOUND);
        }
    }

    /**
     * Returns the first task type whose slot head (max id) is still non-terminal, or {@code null}.
     */
    public String slotConflict(long videoId, Collection<String> types) {
        for (String t : types) {
            Optional<String> status = taskRepo.findLatestStatusByVideoAndTypeForUpdate(videoId, t);
            if (status.isPresent() && !TaskConstants.isTerminal(status.get())) {
                return t;
            }
        }
        return null;
    }

    public CreatedGroup createGroup(long videoId, List<TaskNode> nodes) {
        if (nodes == null || nodes.isEmpty()) {
            throw new IllegalArgumentException("createGroup requires at least one node");
        }
        Map<String, Long> ids = new LinkedHashMap<>();
        List<Long> order = new ArrayList<>(nodes.size());

        for (int i = 0; i < nodes.size(); i++) {
            TaskNode n = nodes.get(i);
            String status = n.status();
            if (status == null || status.isEmpty()) {
                status = (i == 0) ? TaskConstants.STATUS_PENDING : TaskConstants.STATUS_WAITING;
            }
            String payloadJson = null;
            if (n.payload() != null) {
                try {
                    payloadJson = (n.payload() instanceof String s) ? s : mapper.writeValueAsString(n.payload());
                } catch (Exception e) {
                    throw new IllegalStateException("marshal task payload failed", e);
                }
            }
            VideoTaskEntity entity = new VideoTaskEntity();
            entity.setVideoItemId(videoId);
            entity.setTaskType(n.type());
            entity.setGroupId(0L);
            entity.setStatus(status);
            entity.setRetryCount(0);
            entity.setPayloadJson(payloadJson);
            taskMapper.insert(entity);
            long id = entity.getId();
            ids.put(n.type(), id);
            order.add(id);
        }

        long groupId = order.get(0);
        taskRepo.assignGroupId(groupId, order);
        return new CreatedGroup(groupId, ids);
    }

    public long extractDispatchGen(String payloadJson) {
        if (payloadJson == null || payloadJson.isBlank()) {
            return 0L;
        }
        try {
            JsonNode n = mapper.readTree(payloadJson);
            return n.path("dispatch_gen").asLong(0L);
        } catch (Exception e) {
            return 0L;
        }
    }

    public OutKeys extractOutKeys(String payloadJson) {
        if (payloadJson == null || payloadJson.isBlank()) {
            return OutKeys.empty();
        }
        try {
            JsonNode root = mapper.readTree(payloadJson);
            JsonNode ok = root.get("out_keys");
            if (ok == null || ok.isNull() || !ok.isObject()) {
                return OutKeys.empty();
            }
            return mapper.treeToValue(ok, OutKeys.class);
        } catch (Exception e) {
            return OutKeys.empty();
        }
    }

    public String extractPayloadString(String payloadJson, String key) {
        if (payloadJson == null || payloadJson.isBlank()) {
            return "";
        }
        try {
            return mapper.readTree(payloadJson).path(key).asText("");
        } catch (Exception e) {
            return "";
        }
    }

    public RetryPayload prepareRetryPayload(String rawPayload) {
        long curGen = extractDispatchGen(rawPayload);
        List<String> oldKeys = extractOutKeys(rawPayload).all();
        long nextGen = Math.max(curGen, 1L) + 1L;
        Map<String, Object> m = new LinkedHashMap<>();
        if (rawPayload != null && !rawPayload.isBlank()) {
            try {
                m = mapper.readValue(rawPayload, new TypeReference<>() {});
            } catch (Exception ignored) {
                // reset map
            }
        }
        m.remove("out_keys");
        m.put("dispatch_gen", nextGen);
        try {
            return new RetryPayload(mapper.writeValueAsString(m), oldKeys, curGen);
        } catch (Exception e) {
            return new RetryPayload("{\"dispatch_gen\":" + nextGen + "}", oldKeys, curGen);
        }
    }
}

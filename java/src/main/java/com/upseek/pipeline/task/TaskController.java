package com.upseek.pipeline.task;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.pipeline.task.TaskLiveStore.LogEntry;
import com.upseek.pipeline.task.TaskService.CleanupResult;
import com.upseek.pipeline.task.TaskService.RetryFailedResult;
import com.upseek.pipeline.task.TaskService.RetryResult;
import com.upseek.pipeline.task.TaskService.TaskListResponse;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.Iterator;
import java.util.List;
import java.util.Map;
import java.util.Set;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/tasks")
@PreAuthorize("hasRole('MEMBER')")
public class TaskController {

    private static final int MAX_SMALL_JSON_BODY = 64 * 1024;

    private final TaskService taskService;
    private final TaskLiveStore live;
    private final ObjectMapper mapper;

    public TaskController(TaskService taskService, TaskLiveStore live, ObjectMapper mapper) {
        this.taskService = taskService;
        this.live = live;
        this.mapper = mapper;
    }

    @GetMapping
    public TaskListResponse listTasks(
            @RequestParam(name = "video_item_id", required = false) String videoItemIdRaw,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "20") int size) {
        long videoId = parseOptionalVideoId(videoItemIdRaw);
        return taskService.listTasks(videoId, page, size);
    }

    @GetMapping("/events")
    public void taskEvents(
            @RequestParam(name = "video_item_id", required = false) String videoItemIdRaw,
            HttpServletResponse response) {
        long videoId = parseOptionalVideoId(videoItemIdRaw);
        taskService.streamTaskEvents(videoId, response);
    }

    @PostMapping("/cleanup")
    public Map<String, Object> cleanupTasks(HttpServletRequest request) {
        JsonNode root = readStrictJson(request, false, Set.of("scope", "video_item_id"));
        String scope = root.path("scope").asText("");
        if (!"done".equals(scope) && !"all".equals(scope)) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        long videoItemId = parseOptionalJsonVideoId(root);
        CleanupResult res = taskService.cleanupTasks(scope, videoItemId);
        return Map.of("deleted_groups", res.deletedGroups(), "deleted_tasks", res.deletedTasks());
    }

    @PostMapping("/retry-failed")
    public Map<String, Object> retryFailedTasks(HttpServletRequest request) {
        JsonNode root = readStrictJson(request, true, Set.of("video_item_id"));
        long videoItemId = root == null ? 0L : parseOptionalJsonVideoId(root);
        RetryFailedResult res = taskService.retryFailedTasks(videoItemId);
        return Map.of("retried_groups", res.retriedGroups(), "reset_tasks", res.resetTasks());
    }

    @GetMapping("/{group_id}/logs")
    public Map<String, Object> getTaskLogs(
            @PathVariable("group_id") String groupIdRaw,
            @RequestParam(defaultValue = "100") int limit) {
        long groupId = parseGroupId(groupIdRaw);
        int safeLimit = limit <= 0 ? 100 : Math.min(limit, 200);
        try {
            List<LogEntry> entries = live.logs(groupId, safeLimit);
            return Map.of("group_id", groupId, "items", entries);
        } catch (Exception e) {
            throw new ApiException(500, "redis_error");
        }
    }

    @PostMapping("/{group_id}/retry")
    public Map<String, Object> retryTaskGroup(@PathVariable("group_id") String groupIdRaw) {
        long groupId = parseGroupId(groupIdRaw);
        RetryResult res = taskService.retryGroup(groupId);
        return Map.of("group_id", groupId, "reset", res.reset());
    }

    @PostMapping("/{group_id}/cancel")
    public Map<String, Object> cancelTaskGroup(@PathVariable("group_id") String groupIdRaw) {
        long groupId = parseGroupId(groupIdRaw);
        int cancelled = taskService.cancelGroup(groupId);
        return Map.of("group_id", groupId, "cancelled", cancelled);
    }

    @DeleteMapping("/{group_id}")
    public Map<String, Object> deleteTaskGroup(@PathVariable("group_id") String groupIdRaw) {
        long groupId = parseGroupId(groupIdRaw);
        int deleted = taskService.deleteGroup(groupId);
        return Map.of("group_id", groupId, "deleted", deleted);
    }

    private static long parseGroupId(String raw) {
        try {
            long id = Long.parseLong(raw);
            if (id <= 0) {
                throw new ApiException(400, "invalid_group_id");
            }
            return id;
        } catch (NumberFormatException e) {
            throw new ApiException(400, "invalid_group_id");
        }
    }

    private static long parseOptionalVideoId(String raw) {
        if (raw == null || raw.isBlank()) {
            return 0L;
        }
        try {
            long id = Long.parseLong(raw.trim());
            if (id < 0) {
                throw new ApiException(400, "invalid_video_item_id");
            }
            return id;
        } catch (NumberFormatException e) {
            throw new ApiException(400, "invalid_video_item_id");
        }
    }

    private static long parseOptionalJsonVideoId(JsonNode root) {
        JsonNode vidNode = root.get("video_item_id");
        if (vidNode == null) {
            return 0L;
        }
        if (vidNode.isNull() || !vidNode.isIntegralNumber() || !vidNode.canConvertToLong() || vidNode.longValue() < 0) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        return vidNode.longValue();
    }

    private JsonNode readStrictJson(HttpServletRequest request, boolean allowEmpty, Set<String> allowedKeys) {
        byte[] buf;
        try (InputStream in = request.getInputStream()) {
            buf = in.readNBytes(MAX_SMALL_JSON_BODY + 1);
        } catch (IOException e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (buf.length > MAX_SMALL_JSON_BODY) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        String text = new String(buf, StandardCharsets.UTF_8).trim();
        if (text.isEmpty()) {
            if (allowEmpty) {
                return null;
            }
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        JsonNode root;
        try {
            root = mapper.readTree(text);
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (root == null || !root.isObject()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        Iterator<String> it = root.fieldNames();
        while (it.hasNext()) {
            if (!allowedKeys.contains(it.next())) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
        }
        return root;
    }
}

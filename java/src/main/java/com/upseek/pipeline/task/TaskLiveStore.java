package com.upseek.pipeline.task;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.atomic.AtomicLong;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.core.RedisCallback;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.stereotype.Service;

/**
 * Transient Redis-backed task progress and stage logs ({@code upseek:task:progress:{id}},
 * {@code upseek:task:log:{group_id}}), wire-compatible with Go's {@code internal/tasklive}.
 */
@Service
public class TaskLiveStore {

    private static final String PROGRESS_PREFIX = "upseek:task:progress:";
    private static final String LOG_PREFIX = "upseek:task:log:";
    private static final Duration TTL = Duration.ofDays(7);
    private static final int MAX_LOGS = 200;
    private static final Logger log = LoggerFactory.getLogger(TaskLiveStore.class);

    public record Progress(
            int percent,
            String text,
            @JsonInclude(JsonInclude.Include.NON_NULL) Instant updatedAt) {}

    public record LogEntry(
            long id,
            long taskId,
            String type,
            String level,
            String message,
            Instant createdAt) {}

    private final StringRedisTemplate coreRedis;
    private final ObjectMapper mapper;
    private final AtomicLong logIdSeq = new AtomicLong(System.currentTimeMillis() * 1000L);

    public TaskLiveStore(
            @Qualifier("coreRedisTemplate") StringRedisTemplate coreRedis, ObjectMapper mapper) {
        this.coreRedis = coreRedis;
        this.mapper = mapper;
    }

    public void setProgress(long taskId, int percent, String text) {
        if (coreRedis == null || taskId <= 0) {
            return;
        }
        int clamped = Math.max(0, Math.min(100, percent));
        String trimmed = truncateUtf8(text == null ? "" : text, 240);
        String key = PROGRESS_PREFIX + taskId;
        try {
            coreRedis.opsForHash().putAll(key, Map.of(
                    "pct", String.valueOf(clamped),
                    "text", trimmed,
                    "ts", String.valueOf(System.currentTimeMillis())));
            coreRedis.expire(key, TTL);
        } catch (Exception e) {
            log.debug("tasklive setProgress failed task={} err={}", taskId, e.getMessage());
        }
    }

    public void log(long groupId, long taskId, String taskType, String level, String message) {
        if (coreRedis == null || groupId <= 0) {
            return;
        }
        String normLevel = normalizeLevel(level);
        String trimmed = truncateUtf8(message == null ? "" : message, 900);
        long nowMicro = System.currentTimeMillis() * 1000L;
        long entryId = logIdSeq.updateAndGet(prev -> Math.max(prev + 1L, nowMicro));
        LogEntry entry = new LogEntry(
                entryId, taskId, taskType == null ? "" : taskType, normLevel, trimmed, Instant.now());
        try {
            String raw = mapper.writeValueAsString(entry);
            String key = LOG_PREFIX + groupId;
            coreRedis.opsForList().leftPush(key, raw);
            coreRedis.opsForList().trim(key, 0, MAX_LOGS - 1);
            coreRedis.expire(key, TTL);
        } catch (Exception e) {
            log.debug("tasklive log failed group={} err={}", groupId, e.getMessage());
        }
    }

    public Map<Long, Progress> progressFor(Collection<Long> taskIds) {
        if (coreRedis == null || taskIds == null || taskIds.isEmpty()) {
            return Collections.emptyMap();
        }
        List<Long> validIds = taskIds.stream().filter(id -> id != null && id > 0).distinct().toList();
        if (validIds.isEmpty()) {
            return Collections.emptyMap();
        }
        Map<Long, Progress> out = new HashMap<>(validIds.size());
        try {
            List<Object> results = coreRedis.executePipelined(
                    (RedisCallback<Object>) conn -> {
                        for (Long id : validIds) {
                            conn.hashCommands().hGetAll((PROGRESS_PREFIX + id).getBytes(StandardCharsets.UTF_8));
                        }
                        return null;
                    },
                    coreRedis.getStringSerializer());
            for (int i = 0; i < validIds.size() && i < results.size(); i++) {
                Object obj = results.get(i);
                if (obj instanceof Map<?, ?> map && !map.isEmpty()) {
                    String pctRaw = mapString(map, "pct");
                    String text = mapString(map, "text");
                    String tsRaw = mapString(map, "ts");
                    int pct = parseInt(pctRaw);
                    long ts = parseLong(tsRaw);
                    out.put(validIds.get(i), new Progress(pct, text, ts > 0 ? Instant.ofEpochMilli(ts) : null));
                }
            }
        } catch (Exception e) {
            log.debug("tasklive progressFor failed err={}", e.getMessage());
        }
        return out;
    }

    public List<LogEntry> logs(long groupId, int limit) {
        if (coreRedis == null || groupId <= 0) {
            return List.of();
        }
        int safeLimit = Math.max(1, Math.min(limit, MAX_LOGS));
        List<String> raw = coreRedis.opsForList().range(LOG_PREFIX + groupId, 0, safeLimit - 1L);
        if (raw == null || raw.isEmpty()) {
            return List.of();
        }
        List<LogEntry> out = new ArrayList<>(raw.size());
        for (int i = raw.size() - 1; i >= 0; i--) {
            try {
                out.add(mapper.readValue(raw.get(i), LogEntry.class));
            } catch (Exception ignored) {
                // skip malformed entry
            }
        }
        return out;
    }

    public void deleteGroup(long groupId, Collection<Long> taskIds) {
        if (coreRedis == null) {
            return;
        }
        List<String> keys = new ArrayList<>();
        if (groupId > 0) {
            keys.add(LOG_PREFIX + groupId);
        }
        if (taskIds != null) {
            for (Long id : taskIds) {
                if (id != null && id > 0) {
                    keys.add(PROGRESS_PREFIX + id);
                }
            }
        }
        if (!keys.isEmpty()) {
            try {
                coreRedis.delete(keys);
            } catch (Exception ignored) {
                // best effort
            }
        }
    }

    public void clearProgress(Collection<Long> taskIds) {
        if (coreRedis == null || taskIds == null || taskIds.isEmpty()) {
            return;
        }
        List<String> keys = taskIds.stream()
                .filter(id -> id != null && id > 0)
                .map(id -> PROGRESS_PREFIX + id)
                .toList();
        if (!keys.isEmpty()) {
            try {
                coreRedis.delete(keys);
            } catch (Exception ignored) {
                // best effort
            }
        }
    }

    public static String normalizeLevel(String level) {
        if (level == null) {
            return "info";
        }
        return switch (level.toLowerCase(Locale.ROOT)) {
            case "warn", "warning" -> "warn";
            case "error" -> "error";
            default -> "info";
        };
    }

    private static String truncateUtf8(String value, int maxBytes) {
        byte[] bytes = value.getBytes(StandardCharsets.UTF_8);
        if (bytes.length <= maxBytes) {
            return value;
        }
        StringBuilder sb = new StringBuilder();
        int used = 0;
        for (int i = 0; i < value.length(); ) {
            int cp = value.codePointAt(i);
            int charBytes = cp <= 0x7F ? 1 : (cp <= 0x7FF ? 2 : (cp <= 0xFFFF ? 3 : 4));
            if (used + charBytes > maxBytes) {
                break;
            }
            sb.appendCodePoint(cp);
            used += charBytes;
            i += Character.charCount(cp);
        }
        return sb.toString();
    }

    private static String mapString(Map<?, ?> map, String key) {
        Object direct = map.get(key);
        if (direct != null) {
            return asUtf8(direct);
        }
        for (Map.Entry<?, ?> e : map.entrySet()) {
            if (key.equals(asUtf8(e.getKey()))) {
                return asUtf8(e.getValue());
            }
        }
        return "";
    }

    private static String asUtf8(Object v) {
        if (v == null) {
            return "";
        }
        if (v instanceof byte[] bytes) {
            return new String(bytes, StandardCharsets.UTF_8);
        }
        return v.toString();
    }

    private static int parseInt(Object v) {
        if (v == null) {
            return 0;
        }
        try {
            return Integer.parseInt(v.toString());
        } catch (NumberFormatException e) {
            return 0;
        }
    }

    private static long parseLong(Object v) {
        if (v == null) {
            return 0L;
        }
        try {
            return Long.parseLong(v.toString());
        } catch (NumberFormatException e) {
            return 0L;
        }
    }
}

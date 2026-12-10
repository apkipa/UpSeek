package com.upseek.catalog.video;

import com.upseek.catalog.video.VideoService.BatchOutcome;
import com.upseek.catalog.video.VideoService.CreateVideoRequest;
import com.upseek.catalog.video.VideoService.CreatedUrlResult;
import com.upseek.catalog.video.VideoService.VideoView;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.pipeline.task.TaskDag.CreatedGroup;
import com.upseek.pipeline.task.TaskService;
import com.upseek.pipeline.task.TaskService.VideoSnapshot;
import com.upseek.system.auth.SessionPrincipal;
import com.upseek.system.ratelimit.RateLimitService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.util.LinkedHashMap;
import java.util.Map;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/videos")
public class VideoController {

    public record RedoRequest(String target) {}

    private final VideoService videoService;
    private final TaskService taskService;
    private final RateLimitService rateLimit;

    public VideoController(VideoService videoService, TaskService taskService, RateLimitService rateLimit) {
        this.videoService = videoService;
        this.taskService = taskService;
        this.rateLimit = rateLimit;
    }

    @GetMapping
    @PreAuthorize("hasRole('VIEWER')")
    public Map<String, Object> list(
            @RequestParam(name = "creator_id", defaultValue = "0") long creatorId,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "20") int size,
            @RequestParam(defaultValue = "") String q,
            @RequestParam(defaultValue = "") String platform,
            @RequestParam(name = "from_unix", defaultValue = "0") long fromUnix,
            @RequestParam(name = "to_unix", defaultValue = "0") long toUnix,
            @RequestParam(defaultValue = "") String status,
            @RequestParam(defaultValue = "") String sort) {
        return videoService.listVideos(
                creatorId, page, size, q, platform, fromUnix, toUnix, status, sort);
    }

    @GetMapping("/{id}")
    @PreAuthorize("hasRole('VIEWER')")
    public VideoView get(@PathVariable long id) {
        return videoService.getVideo(id);
    }

    @PostMapping
    @PreAuthorize("hasRole('MEMBER')")
    public ResponseEntity<Map<String, Object>> create(
            @RequestBody CreateVideoRequest req, HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("ingest", request, response);
        if (req == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (req.mode() != null && !req.mode().isEmpty() && !"url".equals(req.mode())) {
            throw new ApiException(400, "use_uploads_endpoint");
        }
        long userId = currentUserId();
        if (req.items() != null && !req.items().isEmpty()) {
            BatchOutcome batch = videoService.ingestBatchUrls(userId, req.items());
            HttpStatus st = batch.created() > 0 ? HttpStatus.CREATED : HttpStatus.OK;
            return ResponseEntity.status(st)
                    .body(Map.of(
                            "results", batch.results(),
                            "created", batch.created(),
                            "existing", batch.existing(),
                            "failed", batch.failed()));
        }
        CreatedUrlResult res = videoService.ingestSingleUrl(userId, req.sourceUrl(), req.title());
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("id", res.id());
        body.put("group_id", res.groupId());
        body.put("tasks", res.tasks());
        body.put("title", res.title());
        body.put("duration_sec", res.durationSec());
        return ResponseEntity.status(HttpStatus.CREATED).body(body);
    }

    @DeleteMapping("/{id}")
    @PreAuthorize("hasRole('ADMIN')")
    public Map<String, Object> delete(@PathVariable long id) {
        videoService.deleteVideo(id);
        return Map.of("deleted", id);
    }

    @PostMapping("/{id}/redo")
    @PreAuthorize("hasRole('MEMBER')")
    public ResponseEntity<Map<String, Object>> redo(
            @PathVariable long id,
            @RequestBody RedoRequest req,
            HttpServletRequest request,
            HttpServletResponse response) {
        if (req == null || req.target() == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if ("index".equals(req.target())) {
            return ResponseEntity.ok(videoService.redoSubtitleIndex(id));
        }
        if ("summary".equals(req.target())) {
            rateLimit.enforce("summary", request, response);
        }
        CreatedGroup cg = videoService.redoVideo(id, req.target());
        return ResponseEntity.status(HttpStatus.CREATED)
                .body(Map.of("group_id", cg.groupId(), "tasks", cg.taskIds()));
    }

    @PostMapping("/{id}/summary")
    @PreAuthorize("hasRole('MEMBER')")
    public ResponseEntity<Map<String, Object>> createSummary(
            @PathVariable long id, HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("summary", request, response);
        return ResponseEntity.status(HttpStatus.ACCEPTED).body(videoService.createSummary(id));
    }

    @GetMapping("/{id}/summary")
    @PreAuthorize("hasRole('VIEWER')")
    public Map<String, Object> getSummary(@PathVariable long id) {
        return videoService.getSummary(id);
    }

    @GetMapping("/{id}/snapshot")
    @PreAuthorize("hasRole('VIEWER')")
    public VideoSnapshot snapshot(@PathVariable long id) {
        if (id <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        return taskService.readVideoSnapshot(id);
    }

    @GetMapping("/{id}/events")
    @PreAuthorize("hasRole('VIEWER')")
    public void events(@PathVariable long id, HttpServletResponse response) {
        if (id <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        taskService.streamVideoEvents(id, response);
    }

    private static long currentUserId() {
        SessionPrincipal p = SessionPrincipal.current();
        if (p == null || p.userId() <= 0) {
            throw new ApiException(401, ErrorCodes.UNAUTHORIZED);
        }
        return p.userId();
    }
}

package com.upseek.catalog.preview;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.system.ratelimit.RateLimitService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.util.Map;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/extract")
@PreAuthorize("hasRole('MEMBER')")
public class PreviewController {

    public static final int PREVIEW_LIMIT = 20;

    public record PreviewRequest(String url, int limit) {}

    public record PreviewItemView(
            String sourceUrl,
            String sourceKey,
            String title,
            String partTitle,
            int durationSec,
            String coverUrl,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ownerName,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ownerUid,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String ownerSpaceUrl,
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long archivedVideoId) {}

    public record PreviewCreatorView(
            @JsonInclude(JsonInclude.Include.NON_DEFAULT) long id,
            String platform,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String platformUid,
            String name,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String spaceUrl,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String avatarUrl) {}

    private final PreviewService previewService;
    private final RateLimitService rateLimit;

    public PreviewController(PreviewService previewService, RateLimitService rateLimit) {
        this.previewService = previewService;
        this.rateLimit = rateLimit;
    }

    @PostMapping("/preview")
    public Map<String, Object> preview(
            @RequestBody PreviewRequest req, HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("ingest", request, response);
        if (req == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        return previewService.preview(req.url(), req.limit());
    }
}

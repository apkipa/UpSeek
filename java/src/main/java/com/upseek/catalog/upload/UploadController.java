package com.upseek.catalog.upload;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.catalog.upload.UploadService.UploadCompleteOutcome;
import com.upseek.catalog.upload.UploadService.UploadCompleteRequest;
import com.upseek.catalog.upload.UploadService.UploadInitRequest;
import com.upseek.catalog.upload.UploadService.UploadSignPartsRequest;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.core.HttpBodies;
import com.upseek.system.auth.SessionPrincipal;
import com.upseek.system.ratelimit.RateLimitService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.util.Map;
import java.util.Set;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/uploads")
@PreAuthorize("hasRole('MEMBER')")
public class UploadController {

    private static final int MAX_SMALL_JSON_BODY = 64 * 1024;

    private final UploadService uploadService;
    private final RateLimitService rateLimit;
    private final ObjectMapper mapper;

    public UploadController(UploadService uploadService, RateLimitService rateLimit, ObjectMapper mapper) {
        this.uploadService = uploadService;
        this.rateLimit = rateLimit;
        this.mapper = mapper;
    }

    @PostMapping("/init")
    public Map<String, Object> init(
            @RequestBody UploadInitRequest req, HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("ingest", request, response);
        return uploadService.uploadInit(currentUserId(), req);
    }

    @PostMapping("/{session_id}/parts")
    public Map<String, Object> signParts(
            @PathVariable("session_id") String sessionId, HttpServletRequest request) {
        UploadSignPartsRequest req = readOptionalSignParts(request);
        return uploadService.uploadSignParts(currentUserId(), sessionId, req);
    }

    @PostMapping("/{session_id}/complete")
    public ResponseEntity<Map<String, Object>> complete(
            @PathVariable("session_id") String sessionId, HttpServletRequest request) {
        JsonNode node = HttpBodies.readStrictJsonObject(request, MAX_SMALL_JSON_BODY, mapper, false, null);
        boolean hasSourceUrl = node.has("source_url") && !node.get("source_url").isNull();
        UploadCompleteRequest req;
        try {
            req = mapper.treeToValue(node, UploadCompleteRequest.class);
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        UploadCompleteOutcome out = uploadService.uploadComplete(currentUserId(), sessionId, req, hasSourceUrl);
        return ResponseEntity.status(out.duplicate() ? HttpStatus.OK : HttpStatus.CREATED).body(out.body());
    }

    @DeleteMapping("/{session_id}")
    public Map<String, Object> abort(@PathVariable("session_id") String sessionId) {
        return uploadService.uploadAbort(currentUserId(), sessionId);
    }

    private UploadSignPartsRequest readOptionalSignParts(HttpServletRequest request) {
        JsonNode node = HttpBodies.readStrictJsonObject(
                request, MAX_SMALL_JSON_BODY, mapper, true, Set.of("parts"));
        if (node == null) {
            return new UploadSignPartsRequest(null);
        }
        try {
            return mapper.treeToValue(node, UploadSignPartsRequest.class);
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
    }

    private static long currentUserId() {
        SessionPrincipal p = SessionPrincipal.current();
        if (p == null || p.userId() <= 0) {
            throw new ApiException(401, ErrorCodes.UNAUTHORIZED);
        }
        return p.userId();
    }
}

package com.upseek.catalog.upload;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.catalog.upload.UploadService.UploadCompleteOutcome;
import com.upseek.catalog.upload.UploadService.UploadCompleteRequest;
import com.upseek.catalog.upload.UploadService.UploadInitRequest;
import com.upseek.catalog.upload.UploadService.UploadSignPartsRequest;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.system.auth.SessionPrincipal;
import com.upseek.system.ratelimit.RateLimitService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.Map;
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
        String body = readBounded(request);
        if (body.isEmpty()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        boolean hasSourceUrl;
        UploadCompleteRequest req;
        try {
            JsonNode node = mapper.readTree(body);
            if (node == null || !node.isObject()) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            hasSourceUrl = node.has("source_url") && !node.get("source_url").isNull();
            req = mapper.treeToValue(node, UploadCompleteRequest.class);
        } catch (ApiException e) {
            throw e;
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
        String body = readBounded(request);
        if (body.isEmpty()) {
            return new UploadSignPartsRequest(null);
        }
        try {
            JsonNode node = mapper.readTree(body);
            if (node == null || !node.isObject()) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            var it = node.fieldNames();
            while (it.hasNext()) {
                if (!"parts".equals(it.next())) {
                    throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
                }
            }
            return mapper.treeToValue(node, UploadSignPartsRequest.class);
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
    }

    private static String readBounded(HttpServletRequest request) {
        try (InputStream in = request.getInputStream()) {
            byte[] buf = in.readNBytes(MAX_SMALL_JSON_BODY + 1);
            if (buf.length > MAX_SMALL_JSON_BODY) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            return new String(buf, StandardCharsets.UTF_8).trim();
        } catch (IOException e) {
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

package com.upseek.search;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.search.SearchModels.AllRequest;
import com.upseek.search.SearchModels.AllResult;
import com.upseek.search.SearchModels.SubtitleRequest;
import com.upseek.search.SearchModels.SubtitleResult;
import com.upseek.search.SearchModels.VisualRequest;
import com.upseek.search.SearchModels.VisualResult;
import com.upseek.system.ratelimit.RateLimitService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.io.InputStream;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/search")
@PreAuthorize("hasRole('VIEWER')")
public class SearchController {

    private static final int MAX_TEXT_SEARCH_BYTES = 1 * 1024 * 1024;
    private static final int MAX_VISUAL_SEARCH_BYTES = 16 * 1024 * 1024;
    private static final Logger log = LoggerFactory.getLogger(SearchController.class);

    private final SearchService searchService;
    private final VisualSearchService visualSearchService;
    private final RateLimitService rateLimit;
    private final ObjectMapper mapper;

    public SearchController(
            SearchService searchService,
            VisualSearchService visualSearchService,
            RateLimitService rateLimit,
            ObjectMapper mapper) {
        this.searchService = searchService;
        this.visualSearchService = visualSearchService;
        this.rateLimit = rateLimit;
        this.mapper = mapper;
    }

    @PostMapping("/all")
    public AllResult searchAll(HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("search", request, response);
        AllRequest req = readBoundedJson(request, MAX_TEXT_SEARCH_BYTES, AllRequest.class);
        try {
            return searchService.queryAll(req);
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            log.error("searchAll failed", e);
            throw new ApiException(500, "search_error");
        }
    }

    @PostMapping("/subtitle")
    public SubtitleResult searchSubtitle(HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("search", request, response);
        SubtitleRequest req = readBoundedJson(request, MAX_TEXT_SEARCH_BYTES, SubtitleRequest.class);
        try {
            return searchService.querySubtitles(req);
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            log.error("searchSubtitle failed", e);
            throw new ApiException(500, "search_error");
        }
    }

    @PostMapping("/visual")
    public VisualResult searchVisual(HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("search", request, response);
        VisualRequest req = readBoundedJson(request, MAX_VISUAL_SEARCH_BYTES, VisualRequest.class);
        try {
            return visualSearchService.query(req);
        } catch (BadQueryImageException e) {
            throw new ApiException(400, "invalid_image");
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            log.error("searchVisual failed", e);
            throw new ApiException(500, "search_error");
        }
    }

    private <T> T readBoundedJson(HttpServletRequest request, int maxBytes, Class<T> type) {
        byte[] buf;
        try (InputStream in = request.getInputStream()) {
            buf = in.readNBytes(maxBytes + 1);
        } catch (IOException e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (buf.length == 0 || buf.length > maxBytes) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        try {
            T parsed = mapper.readValue(buf, type);
            if (parsed == null) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            return parsed;
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
    }
}

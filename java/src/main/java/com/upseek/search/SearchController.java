package com.upseek.search;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ApiException;
import com.upseek.core.HttpBodies;
import com.upseek.search.SearchModels.AllRequest;
import com.upseek.search.SearchModels.AllResult;
import com.upseek.search.SearchModels.SubtitleRequest;
import com.upseek.search.SearchModels.SubtitleResult;
import com.upseek.search.SearchModels.VisualRequest;
import com.upseek.search.SearchModels.VisualResult;
import com.upseek.system.ratelimit.RateLimitService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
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
        AllRequest req = HttpBodies.readJson(request, MAX_TEXT_SEARCH_BYTES, mapper, AllRequest.class);
        try {
            return searchService.queryAll(req);
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            throw new ApiException(500, "search_error", e);
        }
    }

    @PostMapping("/subtitle")
    public SubtitleResult searchSubtitle(HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("search", request, response);
        SubtitleRequest req = HttpBodies.readJson(request, MAX_TEXT_SEARCH_BYTES, mapper, SubtitleRequest.class);
        try {
            return searchService.querySubtitles(req);
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            throw new ApiException(500, "search_error", e);
        }
    }

    @PostMapping("/visual")
    public VisualResult searchVisual(HttpServletRequest request, HttpServletResponse response) {
        rateLimit.enforce("search", request, response);
        VisualRequest req = HttpBodies.readJson(request, MAX_VISUAL_SEARCH_BYTES, mapper, VisualRequest.class);
        try {
            return visualSearchService.query(req);
        } catch (BadQueryImageException e) {
            throw new ApiException(400, "invalid_image");
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            throw new ApiException(500, "search_error", e);
        }
    }
}

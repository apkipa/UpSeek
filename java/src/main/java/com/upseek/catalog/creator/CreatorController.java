package com.upseek.catalog.creator;

import com.upseek.catalog.creator.CreatorService.CreateCreatorRequest;
import com.upseek.catalog.creator.CreatorService.CreateCreatorResult;
import com.upseek.catalog.creator.CreatorService.CreatorDetailView;
import java.util.Map;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/creators")
public class CreatorController {

    private final CreatorService creatorService;

    public CreatorController(CreatorService creatorService) {
        this.creatorService = creatorService;
    }

    @GetMapping
    @PreAuthorize("hasRole('VIEWER')")
    public Map<String, Object> list(
            @RequestParam(defaultValue = "") String q,
            @RequestParam(defaultValue = "") String platform,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "20") int size) {
        return creatorService.listCreators(q, platform, page, size);
    }

    @PostMapping
    @PreAuthorize("hasRole('MEMBER')")
    public ResponseEntity<CreateCreatorResult> create(@RequestBody CreateCreatorRequest req) {
        CreateCreatorResult res = creatorService.createCreator(req);
        return ResponseEntity.status(res.existing() ? HttpStatus.OK : HttpStatus.CREATED).body(res);
    }

    @GetMapping("/{id}")
    @PreAuthorize("hasRole('VIEWER')")
    public CreatorDetailView get(@PathVariable long id) {
        return creatorService.getCreator(id);
    }
}

package com.upseek.catalog.preview;

import com.upseek.catalog.preview.ExtractorRpcClient.PreviewItem;
import com.upseek.catalog.preview.ExtractorRpcClient.PreviewRpcResult;
import com.upseek.catalog.preview.PreviewController.PreviewCreatorView;
import com.upseek.catalog.preview.PreviewController.PreviewItemView;
import com.upseek.core.ApiException;
import com.upseek.core.UrlRules;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.CreatorRepository.CreatorPreviewRow;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.ArchivedVideoRow;
import com.upseek.storage.S3StorageService;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.springframework.stereotype.Service;

/**
 * URL extraction preview service: calls Go Extractor RPC and annotates
 * already-archived videos and known creators via DAL repositories.
 */
@Service
public class PreviewService {

    private final ExtractorRpcClient extractorRpc;
    private final CreatorRepository creatorRepo;
    private final VideoRepository videoRepo;
    private final S3StorageService storage;

    public PreviewService(
            ExtractorRpcClient extractorRpc,
            CreatorRepository creatorRepo,
            VideoRepository videoRepo,
            S3StorageService storage) {
        this.extractorRpc = extractorRpc;
        this.creatorRepo = creatorRepo;
        this.videoRepo = videoRepo;
        this.storage = storage;
    }

    public Map<String, Object> preview(String rawUrl, int requestedLimit) {
        String raw = rawUrl == null ? "" : rawUrl.trim();
        if (raw.isEmpty()) {
            throw new ApiException(400, "url_required");
        }
        if (!UrlRules.isHttpUrl(raw)) {
            throw new ApiException(400, "invalid_url");
        }
        int limit = (requestedLimit <= 0 || requestedLimit > PreviewController.PREVIEW_LIMIT)
                ? PreviewController.PREVIEW_LIMIT
                : requestedLimit;
        String platformHint = UrlRules.detectPlatform(raw);
        if (platformHint.isEmpty() || "other".equals(platformHint)) {
            throw new ApiException(400, "unsupported_platform");
        }

        PreviewRpcResult rpc = extractorRpc.preview(raw, limit);
        List<PreviewItemView> annotated = annotateArchived(rpc.platform(), rpc.items());
        Map<String, Object> out = new LinkedHashMap<>();
        out.put("platform", rpc.platform());
        out.put("limit", limit);
        out.put("items", annotated);
        PreviewCreatorView creator = lookupPreviewCreator(rpc.platform(), rpc.items());
        if (creator != null) {
            out.put("creator", creator);
        }
        return out;
    }

    private PreviewCreatorView lookupPreviewCreator(String platform, List<PreviewItem> items) {
        String uid = "";
        String name = "";
        String spaceUrl = "";
        for (PreviewItem it : items) {
            if (uid.isEmpty() && it.ownerUid() != null && !it.ownerUid().isBlank()) {
                uid = it.ownerUid().trim();
            }
            if (name.isEmpty() && it.ownerName() != null && !it.ownerName().isBlank()) {
                name = it.ownerName().trim();
            }
            if (spaceUrl.isEmpty() && it.ownerSpaceUrl() != null && !it.ownerSpaceUrl().isBlank()) {
                spaceUrl = it.ownerSpaceUrl().trim();
            }
            if (!uid.isEmpty() && !name.isEmpty() && !spaceUrl.isEmpty()) {
                break;
            }
        }
        if (uid.isEmpty() && name.isEmpty()) {
            return null;
        }
        long id = 0L;
        String avatarUrl = "";
        if (!uid.isEmpty()) {
            Optional<CreatorPreviewRow> found = creatorRepo.findPreviewByPlatformAndUid(platform, uid);
            if (found.isPresent()) {
                CreatorPreviewRow r = found.get();
                id = r.id();
                avatarUrl = r.avatarKey().isEmpty() ? "" : storage.presignGet(r.avatarKey());
                if (name.isEmpty() && !r.name().isEmpty()) {
                    name = r.name();
                }
                if (spaceUrl.isEmpty() && !r.spaceUrl().isEmpty()) {
                    spaceUrl = r.spaceUrl();
                }
            }
        }
        return new PreviewCreatorView(id, platform, uid, name, spaceUrl, avatarUrl);
    }

    private List<PreviewItemView> annotateArchived(String platform, List<PreviewItem> items) {
        if (items == null || items.isEmpty()) {
            return List.of();
        }
        Set<String> seenBase = new HashSet<>();
        List<String> baseKeys = new ArrayList<>();
        for (PreviewItem it : items) {
            String base = baseSourceKey(it.sourceKey());
            if (!base.isEmpty() && seenBase.add(base)) {
                baseKeys.add(base);
            }
        }
        Map<String, Long> byExactKey = new HashMap<>();
        Map<String, Long> bySourceUrl = new HashMap<>();
        Map<String, Long> byBaseKey = new HashMap<>();
        for (ArchivedVideoRow row : videoRepo.findArchivedByBaseKeys(platform, baseKeys)) {
            long id = row.id();
            String sk = row.sourceKey();
            String su = row.sourceUrl();
            if (sk != null && !sk.isEmpty()) {
                byExactKey.putIfAbsent(sk, id);
                byBaseKey.putIfAbsent(baseSourceKey(sk), id);
            }
            if (su != null && !su.isEmpty()) {
                bySourceUrl.putIfAbsent(su, id);
            }
        }

        List<PreviewItemView> out = new ArrayList<>(items.size());
        for (PreviewItem it : items) {
            long archivedId = 0L;
            if (it.sourceKey() != null && byExactKey.containsKey(it.sourceKey())) {
                archivedId = byExactKey.get(it.sourceKey());
            } else if (it.sourceUrl() != null && bySourceUrl.containsKey(it.sourceUrl())) {
                archivedId = bySourceUrl.get(it.sourceUrl());
            } else if (it.sourceKey() != null && !it.sourceKey().contains(":") && byBaseKey.containsKey(it.sourceKey())) {
                archivedId = byBaseKey.get(it.sourceKey());
            }
            out.add(new PreviewItemView(
                    it.sourceUrl(),
                    it.sourceKey(),
                    it.title(),
                    it.partTitle(),
                    it.durationSec(),
                    it.coverUrl(),
                    it.ownerName(),
                    it.ownerUid(),
                    it.ownerSpaceUrl(),
                    archivedId));
        }
        return out;
    }

    private static String baseSourceKey(String k) {
        if (k == null) {
            return "";
        }
        String s = k.trim();
        int idx = s.indexOf(':');
        return idx > 0 ? s.substring(0, idx) : s;
    }
}

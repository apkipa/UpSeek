package com.upseek.catalog.creator;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.upseek.catalog.preview.ExtractorRpcClient;
import com.upseek.catalog.preview.ExtractorRpcClient.ResolvedCreator;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.core.UrlRules;
import com.upseek.dal.entity.CreatorEntity;
import com.upseek.dal.mapper.CreatorMapper;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.CreatorRepository.CreatorDetailRow;
import com.upseek.dal.repo.CreatorRepository.CreatorRow;
import com.upseek.dal.repo.CreatorRepository.CreatorWithCountRow;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.search.SearchModels.CreatorItem;
import com.upseek.search.SearchService;
import com.upseek.search.SearchService.CreatorSearchPage;
import com.upseek.search.SubtitleNorm;
import com.upseek.storage.ObjGcService;
import com.upseek.storage.ObjectKeys;
import com.upseek.storage.S3StorageService;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionTemplate;

@Service
public class CreatorService {

    private static final Set<String> SUPPORTED_PLATFORMS = Set.of("bilibili", "youtube");

    public record CreatorView(
            long id,
            String platform,
            String platformUid,
            String name,
            String avatarUrl,
            String spaceUrl,
            int videoCount) {}

    public record CreatorStats(
            long durationSec,
            int ccReady,
            int asrReady,
            int indexReady,
            int visualReady,
            int summaryReady) {}

    public record CreatorDetailView(
            long id,
            String platform,
            String platformUid,
            String name,
            String avatarUrl,
            String spaceUrl,
            int videoCount,
            String createdAt,
            String updatedAt,
            @JsonInclude(JsonInclude.Include.ALWAYS) String lastArchivedAt,
            CreatorStats stats) {}

    public record CreateCreatorRequest(
            String platform, String platformUid, String name, String spaceUrl, String url) {}

    public record CreateCreatorResult(
            long id,
            String platform,
            String platformUid,
            String name,
            String avatarUrl,
            String spaceUrl,
            int videoCount,
            boolean existing) {}

    private final CreatorMapper creatorMapper;
    private final CreatorRepository creatorRepo;
    private final VideoRepository videoRepo;
    private final TransactionTemplate txTemplate;
    private final SearchService searchService;
    private final ExtractorRpcClient extractorRpc;
    private final AvatarWebpEncoder avatarEncoder;
    private final S3StorageService storage;
    private final ObjGcService objGc;
    private final AiProviderService aiProviders;

    public CreatorService(
            CreatorMapper creatorMapper,
            CreatorRepository creatorRepo,
            VideoRepository videoRepo,
            TransactionTemplate txTemplate,
            SearchService searchService,
            ExtractorRpcClient extractorRpc,
            AvatarWebpEncoder avatarEncoder,
            S3StorageService storage,
            ObjGcService objGc,
            AiProviderService aiProviders) {
        this.creatorMapper = creatorMapper;
        this.creatorRepo = creatorRepo;
        this.videoRepo = videoRepo;
        this.txTemplate = txTemplate;
        this.searchService = searchService;
        this.extractorRpc = extractorRpc;
        this.avatarEncoder = avatarEncoder;
        this.storage = storage;
        this.objGc = objGc;
        this.aiProviders = aiProviders;
    }

    public Map<String, Object> listCreators(String rawQ, String rawPlatform, int page, int size) {
        int safeSize = (size < 1 || size > 100) ? 20 : size;
        String q = rawQ == null ? "" : rawQ.trim();
        String platform = rawPlatform == null ? "" : rawPlatform.trim();

        int videoTotal = (int) videoRepo.countAll();
        List<String> platforms = creatorRepo.listDistinctPlatforms();

        if (!q.isEmpty()) {
            CreatorSearchPage found = searchService.searchCreators(q, platform, page, safeSize);
            int total = found.total();
            int maxPage = total > 0 ? (total + safeSize - 1) / safeSize : 1;
            int safePage = Math.min(Math.max(page, 1), maxPage);
            List<CreatorView> items = found.items().stream()
                    .map(this::fromSearchItem)
                    .toList();
            return Map.of(
                    "items", items,
                    "total", total,
                    "page", safePage,
                    "size", safeSize,
                    "video_total", videoTotal,
                    "platforms", platforms);
        }

        int total = creatorRepo.countCreators(platform);
        int maxPage = total > 0 ? (total + safeSize - 1) / safeSize : 1;
        int safePage = Math.min(Math.max(page, 1), maxPage);
        int offset = (safePage - 1) * safeSize;

        List<CreatorRow> rows = creatorRepo.listCreatorsPage(platform, safeSize, offset);
        List<Long> ids = rows.stream().map(CreatorRow::id).toList();
        Map<Long, Integer> counts = videoRepo.countByCreatorIds(ids);

        List<CreatorView> items = new ArrayList<>(rows.size());
        for (CreatorRow r : rows) {
            items.add(new CreatorView(
                    r.id(),
                    r.platform(),
                    r.platformUid(),
                    r.name(),
                    presign(r.avatarKey()),
                    r.spaceUrl(),
                    counts.getOrDefault(r.id(), 0)));
        }

        return Map.of(
                "items", items,
                "total", total,
                "page", safePage,
                "size", safeSize,
                "video_total", videoTotal,
                "platforms", platforms);
    }

    public CreatorDetailView getCreator(long id) {
        if (id <= 0) {
            throw new ApiException(400, "bad_creator_id");
        }
        String activeSpace = aiProviders.resolveVisualOptional(null).map(ResolvedModel::space).orElse("");
        CreatorDetailRow r = creatorRepo.findDetailById(id, SubtitleNorm.CURRENT_NORM_VERSION, activeSpace)
                .orElseThrow(() -> new ApiException(404, "creator_not_found"));
        return new CreatorDetailView(
                r.id(),
                r.platform(),
                r.platformUid(),
                r.name(),
                presign(r.avatarKey()),
                r.spaceUrl(),
                r.videoCount(),
                r.createdAt(),
                r.updatedAt(),
                r.lastArchivedAt(),
                new CreatorStats(
                        r.durationSec(),
                        r.ccReady(),
                        r.asrReady(),
                        r.indexReady(),
                        r.visualReady(),
                        r.summaryReady()));
    }

    public CreateCreatorResult createCreator(CreateCreatorRequest req) {
        if (req == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        String rawUrl = req.url() == null ? "" : req.url().trim();
        String customSpace = req.spaceUrl() == null ? "" : req.spaceUrl().trim();
        if (!customSpace.isEmpty() && !UrlRules.isHttpUrl(customSpace)) {
            throw new ApiException(400, "invalid_url");
        }

        String platform;
        String uid;
        String name;
        String spaceUrl;
        String avatarUrl = "";

        if (!rawUrl.isEmpty()) {
            if (!UrlRules.isHttpUrl(rawUrl)) {
                throw new ApiException(400, "invalid_url");
            }
            String detected = UrlRules.detectPlatform(rawUrl);
            if (detected.isEmpty() || "other".equals(detected)) {
                throw new ApiException(400, "unsupported_platform");
            }
            String reqPlat = req.platform() == null ? "" : req.platform().trim().toLowerCase(Locale.ROOT);
            if (!reqPlat.isEmpty() && !reqPlat.equals(detected)) {
                throw new ApiException(400, "platform_mismatch");
            }
            ResolvedCreator resolved = extractorRpc.resolveCreator(rawUrl, req.name());
            platform = resolved.platform().isEmpty() ? detected : resolved.platform();
            uid = resolved.uid() == null ? "" : resolved.uid().trim();
            name = resolved.name() == null ? "" : resolved.name().trim();
            spaceUrl = UrlRules.isHttpUrl(resolved.spaceUrl()) ? resolved.spaceUrl().trim() : "";
            avatarUrl = resolved.avatarUrl() == null ? "" : resolved.avatarUrl().trim();
            if (req.name() != null && !req.name().trim().isEmpty()) {
                name = req.name().trim();
            }
            if (!customSpace.isEmpty()) {
                spaceUrl = customSpace;
            }
            if (uid.isEmpty()) {
                uid = name;
            }
            if (name.isEmpty() || uid.isEmpty()) {
                throw new ApiException(502, "extractor_error");
            }
        } else {
            name = req.name() == null ? "" : req.name().trim();
            if (name.isEmpty()) {
                throw new ApiException(400, "name_required");
            }
            platform = req.platform() == null || req.platform().isBlank()
                    ? "other"
                    : req.platform().trim().toLowerCase(Locale.ROOT);
            if (!"other".equals(platform) && !SUPPORTED_PLATFORMS.contains(platform)) {
                throw new ApiException(400, "unsupported_platform");
            }
            uid = req.platformUid() == null ? "" : req.platformUid().trim();
            spaceUrl = customSpace;
            if ("other".equals(platform)) {
                if (uid.isEmpty()) {
                    uid = "custom_" + UUID.randomUUID();
                }
            } else {
                if (uid.isEmpty()) {
                    throw new ApiException(400, "platform_uid_required");
                }
                if ("bilibili".equals(platform) && spaceUrl.isEmpty() && isDigitsOnly(uid)) {
                    spaceUrl = "https://space.bilibili.com/" + uid;
                }
            }
        }

        byte[] avatarWebp = avatarEncoder.fetchAndEncode(avatarUrl);
        CreatorEntity entity = new CreatorEntity();
        entity.setPlatform(platform);
        entity.setPlatformUid(uid);
        entity.setName(name);
        entity.setAvatarKey("");
        entity.setSpaceUrl(spaceUrl);

        try {
            creatorMapper.insert(entity);
        } catch (DuplicateKeyException e) {
            if (!spaceUrl.isEmpty()) {
                creatorRepo.fillEmptySpaceUrlByPlatformUid(spaceUrl, platform, uid);
            }
            ExistingCreator existing = loadCreatorByUid(platform, uid);
            String finalAvatarUrl = existing.view().avatarUrl();
            if (existing.avatarKey().isEmpty() && avatarWebp != null && avatarWebp.length > 0) {
                String stored = storeCreatorAvatar(existing.view().id(), avatarWebp);
                if (!stored.isEmpty()) {
                    finalAvatarUrl = presign(stored);
                }
            }
            CreatorView v = existing.view();
            return new CreateCreatorResult(
                    v.id(), v.platform(), v.platformUid(), v.name(), finalAvatarUrl, v.spaceUrl(), v.videoCount(), true);
        }

        String storedAvatarKey = "";
        if (avatarWebp != null && avatarWebp.length > 0) {
            storedAvatarKey = storeCreatorAvatar(entity.getId(), avatarWebp);
        }
        return new CreateCreatorResult(
                entity.getId(), platform, uid, name, presign(storedAvatarKey), spaceUrl, 0, false);
    }

    private record ExistingCreator(CreatorView view, String avatarKey) {}

    private ExistingCreator loadCreatorByUid(String platform, String uid) {
        CreatorWithCountRow r = creatorRepo.findWithVideoCountByUid(platform, uid);
        CreatorView v = new CreatorView(
                r.id(),
                r.platform(),
                r.platformUid(),
                r.name(),
                presign(r.avatarKey()),
                r.spaceUrl(),
                r.videoCount());
        return new ExistingCreator(v, r.avatarKey());
    }

    private String storeCreatorAvatar(long creatorId, byte[] webp) {
        if (creatorId <= 0 || webp == null || webp.length == 0 || storage == null) {
            return "";
        }
        String key = ObjectKeys.creatorAvatarKey(creatorId, ObjectKeys.newToken());
        try {
            objGc.stage(ObjGcService.STAGE_GRACE, key);
            storage.putBytesImmutable(key, webp, "image/webp");
        } catch (Exception e) {
            objGc.expedite(key);
            return "";
        }
        try {
            String committed = txTemplate.execute(tx -> {
                if (!creatorRepo.claimEmptyAvatarKey(creatorId, key)) {
                    objGc.expedite(key);
                    return creatorRepo.findAvatarKeyById(creatorId);
                }
                objGc.disarmStaged(key);
                return key;
            });
            return committed == null ? "" : committed;
        } catch (Exception e) {
            objGc.expedite(key);
            return "";
        }
    }

    private CreatorView fromSearchItem(CreatorItem it) {
        return new CreatorView(
                it.id(), it.platform(), it.platformUid(), it.name(), it.avatarUrl(), it.spaceUrl(), it.videoCount());
    }

    private String presign(String key) {
        return (storage == null || key == null || key.isEmpty()) ? "" : storage.presignGet(key);
    }

    private static boolean isDigitsOnly(String s) {
        if (s == null || s.isEmpty()) {
            return false;
        }
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c < '0' || c > '9') {
                return false;
            }
        }
        return true;
    }
}

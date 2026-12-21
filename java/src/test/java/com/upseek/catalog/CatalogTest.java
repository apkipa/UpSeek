package com.upseek.catalog;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyLong;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;
import com.upseek.catalog.creator.AvatarWebpEncoder;
import com.upseek.catalog.preview.ExtractorRpcClient;
import com.upseek.catalog.preview.ExtractorRpcClient.MetaRpcResult;
import com.upseek.catalog.preview.ExtractorRpcClient.PreviewRpcResult;
import com.upseek.catalog.upload.UploadService;
import com.upseek.catalog.upload.UploadService.PartsCheck;
import com.upseek.catalog.upload.UploadService.UploadCompleteRequest;
import com.upseek.catalog.upload.UploadService.UploadSession;
import com.upseek.catalog.video.VideoService;
import com.upseek.core.ApiException;
import com.upseek.core.JsonCodec;
import com.upseek.core.UpseekProperties;
import com.upseek.dal.mapper.VideoItemMapper;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.TaskRepository;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.dal.repo.VideoRepository.RedoVideoRow;
import com.upseek.dal.repo.VideoRepository.SubtitleStatusRow;
import com.upseek.dal.repo.VideoRepository.SummaryMetaRow;
import com.upseek.pipeline.orchestrator.OrchestratorService;
import com.upseek.pipeline.task.SseEventBus;
import com.upseek.pipeline.task.TaskConstants;
import com.upseek.pipeline.task.TaskDag;
import com.upseek.pipeline.task.TaskDag.CreatedGroup;
import com.upseek.pipeline.task.TaskLiveStore;
import com.upseek.search.EsIndexService;
import com.upseek.search.SearchService;
import com.upseek.search.VisualSearchService;
import com.upseek.storage.NotStagedException;
import com.upseek.storage.ObjGcService;
import com.upseek.storage.S3StorageService;
import com.upseek.storage.S3StorageService.ObjectDigest;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.SysConfigService;
import java.awt.image.BufferedImage;
import java.io.ByteArrayOutputStream;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.TimeUnit;
import javax.imageio.ImageIO;
import org.junit.jupiter.api.Test;
import org.redisson.api.RLock;
import org.redisson.api.RedissonClient;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.core.ValueOperations;
import org.springframework.transaction.support.TransactionCallback;
import org.springframework.transaction.support.TransactionTemplate;
import software.amazon.awssdk.services.s3.model.Part;

class CatalogTest {

    private final ObjectMapper mapper = new JsonCodec().objectMapper();

    @Test
    void uploadPartMathAndLifetimeCapWork() {
        assertThat(UploadService.isValidSessionId("u_abc-123_XYZ")).isTrue();
        assertThat(UploadService.isValidSessionId("bad_123")).isFalse();
        assertThat(UploadService.isValidSessionId("u_../etc")).isFalse();

        long partSize = 8L << 20;
        long totalSize = (16L << 20) + 1234;
        assertThat(UploadService.totalParts(totalSize, partSize)).isEqualTo(3);
        assertThat(UploadService.partByteSize(totalSize, partSize, 1)).isEqualTo(partSize);
        assertThat(UploadService.partByteSize(totalSize, partSize, 3)).isEqualTo(1234);

        List<Part> partial = List.of(
                Part.builder().partNumber(1).size(partSize).eTag("\"e1\"").build(),
                Part.builder().partNumber(2).size(100L).eTag("\"e2\"").build());
        assertThat(UploadService.missingParts(totalSize, partSize, partial)).containsExactly(2, 3);
        PartsCheck bad = UploadService.validateCompletedParts(totalSize, partSize, partial);
        assertThat(bad.ok()).isFalse();

        List<Part> full = List.of(
                Part.builder().partNumber(1).size(partSize).eTag("\"e1\"").build(),
                Part.builder().partNumber(2).size(partSize).eTag("\"e2\"").build(),
                Part.builder().partNumber(3).size(1234L).eTag("\"e3\"").build());
        PartsCheck good = UploadService.validateCompletedParts(totalSize, partSize, full);
        assertThat(good.ok()).isTrue();
        assertThat(good.gotBytes()).isEqualTo(totalSize);
        assertThat(good.completedParts()).hasSize(3);

        // 20h absolute lifetime cap
        Instant now = Instant.parse("2026-12-10T20:00:00Z");
        Instant created19hAgo = now.minus(Duration.ofHours(19));
        assertThat(UploadService.sessionRemainingTtl(created19hAgo.getEpochSecond(), now))
                .isEqualTo(Duration.ofHours(1));
        Instant created21hAgo = now.minus(Duration.ofHours(21));
        assertThat(UploadService.sessionRemainingTtl(created21hAgo.getEpochSecond(), now))
                .isEqualTo(Duration.ZERO);
    }

    @Test
    @SuppressWarnings("unchecked")
    void uploadCompleteHandlesShaMismatchAndNotStagedRollback() throws Exception {
        VideoItemMapper videoMapper = mock(VideoItemMapper.class);
        CreatorRepository creatorRepo = mock(CreatorRepository.class);
        VideoRepository videoRepo = mock(VideoRepository.class);
        TransactionTemplate tx = mock(TransactionTemplate.class);
        StringRedisTemplate redis = mock(StringRedisTemplate.class);
        ValueOperations<String, String> valueOps = mock(ValueOperations.class);
        when(redis.opsForValue()).thenReturn(valueOps);
        RedissonClient redisson = mock(RedissonClient.class);
        RLock lock = mock(RLock.class);
        when(redisson.getLock(anyString())).thenReturn(lock);
        when(lock.tryLock(0, -1, TimeUnit.MILLISECONDS)).thenReturn(true);
        when(lock.isHeldByCurrentThread()).thenReturn(true);

        S3StorageService storage = mock(S3StorageService.class);
        ObjGcService objGc = mock(ObjGcService.class);
        TaskDag dag = mock(TaskDag.class);
        OrchestratorService orch = mock(OrchestratorService.class);
        EsIndexService es = mock(EsIndexService.class);
        SseEventBus sse = mock(SseEventBus.class);

        UploadService svc = new UploadService(
                videoMapper, creatorRepo, videoRepo, tx, redis, redisson, storage, objGc, dag, orch, es, sse, mapper);

        String sha = "a".repeat(64);
        UploadSession sess = new UploadSession(
                "u_test1", 7L, 1L, "", "demo.mp4", "uploads/abc.mp4", sha, 1024L, 8L << 20, "", 1700000000L, 0, 0, null);
        when(valueOps.get("upseek:upload:sess:u_test1")).thenReturn(mapper.writeValueAsString(sess));
        when(creatorRepo.findPlatformById(1L)).thenReturn(Optional.of("other"));

        // Case 1: SHA mismatch expedites GC and deletes session -> 409 sha256_mismatch
        when(storage.objectSha256("uploads/abc.mp4")).thenReturn(new ObjectDigest("b".repeat(64), 1024L));
        assertThatThrownBy(() -> svc.uploadComplete(
                        7L, "u_test1", new UploadCompleteRequest(1L, "Title", "", "", null, null), false))
                .isInstanceOf(ApiException.class)
                .satisfies(e -> {
                    ApiException api = (ApiException) e;
                    assertThat(api.getHttpStatus()).isEqualTo(409);
                    assertThat(api.getErrorCode()).isEqualTo("sha256_mismatch");
                });
        verify(objGc).expedite("uploads/abc.mp4");

        // Case 2: SHA matches, but DisarmStaged throws NotStagedException -> 409 upload_session_lost
        when(storage.objectSha256("uploads/abc.mp4")).thenReturn(new ObjectDigest(sha, 1024L));
        when(tx.execute(any())).thenThrow(new NotStagedException("uploads/abc.mp4"));
        assertThatThrownBy(() -> svc.uploadComplete(
                        7L, "u_test1", new UploadCompleteRequest(1L, "Title", "", "", null, null), false))
                .isInstanceOf(ApiException.class)
                .satisfies(e -> {
                    ApiException api = (ApiException) e;
                    assertThat(api.getHttpStatus()).isEqualTo(409);
                    assertThat(api.getErrorCode()).isEqualTo("upload_session_lost");
                });
    }

    @Test
    void getSummaryStripsInternalKeysAndDetectsStaleness() throws Exception {
        VideoRepository videoRepo = mock(VideoRepository.class);
        S3StorageService storage = mock(S3StorageService.class);
        VideoService svc = new VideoService(
                mock(VideoItemMapper.class),
                mock(CreatorRepository.class),
                videoRepo,
                mock(TaskRepository.class),
                mock(TransactionTemplate.class),
                mock(RedissonClient.class),
                mock(ExtractorRpcClient.class),
                mock(EsIndexService.class),
                mock(SearchService.class),
                mock(VisualSearchService.class),
                mock(TaskDag.class),
                mock(OrchestratorService.class),
                mock(TaskLiveStore.class),
                mock(SseEventBus.class),
                storage,
                mock(ObjGcService.class),
                mock(AiProviderService.class),
                mapper);

        when(videoRepo.findSummaryMeta(42L)).thenReturn(Optional.of(new SummaryMetaRow(
                "READY",
                "videos/42/summary_1.json",
                "videos/42/asr_new.json",
                "",
                "videos/42/sprite_1.pack",
                "bilibili",
                "https://www.bilibili.com/video/BV1xx411c7mD")));
        String storedJson = """
                {
                  "overall_summary": "Overview text",
                  "chapters": [
                    {"start_sec": 60, "end_sec": 120, "title": "Part 2", "summary": "Second"},
                    {"start_sec": 10, "end_sec": 60, "title": "Part 1", "summary": "First"}
                  ],
                  "src_asr_key": "videos/42/asr_old.json",
                  "src_cc_key": "",
                  "src_sprite_key": "videos/42/sprite_1.pack"
                }""";
        when(storage.getBytes("videos/42/summary_1.json")).thenReturn(storedJson.getBytes(StandardCharsets.UTF_8));

        Map<String, Object> result = svc.getSummary(42L);
        JsonNode json = mapper.readTree(mapper.writeValueAsString(result));
        assertThat(json.path("available").asBoolean()).isTrue();
        assertThat(json.path("stale").asBoolean()).isTrue();
        assertThat(json.path("summary").has("src_asr_key")).isFalse();
        assertThat(json.path("summary").has("src_cc_key")).isFalse();
        assertThat(json.path("summary").has("src_sprite_key")).isFalse();
        assertThat(json.path("summary").path("chapters").get(0).path("title").asText()).isEqualTo("Part 1");
        assertThat(json.path("summary").path("chapters").get(0).path("jump_url").asText())
                .isEqualTo("https://www.bilibili.com/video/BV1xx411c7mD?p=1&t=10");

        // Vision-only summary (empty asr/cc keys) becomes stale when sprite_key changes, and fresh when unchanged
        when(videoRepo.findSummaryMeta(43L)).thenReturn(Optional.of(new SummaryMetaRow(
                "READY",
                "videos/43/summary_1.json",
                "",
                "",
                "videos/43/sprite_v1.pack",
                "bilibili",
                "https://www.bilibili.com/video/BV1xx411c7mD")));
        String visionOnlyJson = """
                {
                  "overall_summary": "Silent animation",
                  "chapters": [{"start_sec": 0, "end_sec": 60, "title": "Intro", "summary": "Scene 1"}],
                  "src_asr_key": "",
                  "src_cc_key": "",
                  "src_sprite_key": "videos/43/sprite_v1.pack"
                }""";
        when(storage.getBytes("videos/43/summary_1.json")).thenReturn(visionOnlyJson.getBytes(StandardCharsets.UTF_8));
        assertThat(svc.getSummary(43L).get("stale")).isEqualTo(false);

        when(videoRepo.findSummaryMeta(43L)).thenReturn(Optional.of(new SummaryMetaRow(
                "READY",
                "videos/43/summary_1.json",
                "",
                "",
                "videos/43/sprite_v2.pack",
                "bilibili",
                "https://www.bilibili.com/video/BV1xx411c7mD")));
        assertThat(svc.getSummary(43L).get("stale")).isEqualTo(true);
    }

    @Test
    void summaryGateAllowsVisionSpriteOnlyAndBlocksWithoutVisionOrSprite() {
        VideoRepository videoRepo = mock(VideoRepository.class);
        TransactionTemplate tx = mock(TransactionTemplate.class);
        when(tx.execute(any())).thenAnswer(inv -> {
            TransactionCallback<?> cb = inv.getArgument(0);
            return cb.doInTransaction(null);
        });
        TaskDag taskDag = mock(TaskDag.class);
        OrchestratorService orch = mock(OrchestratorService.class);
        SseEventBus sseBus = mock(SseEventBus.class);
        AiProviderService aiProviders = mock(AiProviderService.class);

        VideoService svc = new VideoService(
                mock(VideoItemMapper.class),
                mock(CreatorRepository.class),
                videoRepo,
                mock(TaskRepository.class),
                tx,
                mock(RedissonClient.class),
                mock(ExtractorRpcClient.class),
                mock(EsIndexService.class),
                mock(SearchService.class),
                mock(VisualSearchService.class),
                taskDag,
                orch,
                mock(TaskLiveStore.class),
                sseBus,
                mock(S3StorageService.class),
                mock(ObjGcService.class),
                aiProviders,
                mapper);

        when(aiProviders.isLlmConfigured()).thenReturn(true);
        when(taskDag.createGroup(eq(21L), any()))
                .thenReturn(new CreatedGroup(99L, Map.of(TaskConstants.TYPE_SUMMARY, 1001L)));

        // Silent video with READY sprite: blocked when LLM vision+sprite is disabled
        when(videoRepo.findSubtitleStatuses(21L))
                .thenReturn(new SubtitleStatusRow("EMPTY", "EMPTY", "READY"));
        when(aiProviders.isLlmVisionSpriteEnabled()).thenReturn(false);
        assertThatThrownBy(() -> svc.createSummary(21L))
                .isInstanceOf(ApiException.class)
                .hasMessage("no_subtitles");

        // Same silent video succeeds once LLM vision + summary.sprite.max_sheets > 0 is enabled
        when(aiProviders.isLlmVisionSpriteEnabled()).thenReturn(true);
        Map<String, Object> created = svc.createSummary(21L);
        assertThat(created).containsEntry("group_id", 99L).containsEntry("task_id", 1001L);
        verify(orch).dispatchGroup(99L);

        // Redo summary follows the exact same gate
        when(videoRepo.findForRedoForUpdate(21L)).thenReturn(Optional.of(new RedoVideoRow(
                "https://www.bilibili.com/video/BV1ph4y1g75E",
                "URL_FETCH",
                "READY",
                "EMPTY",
                "EMPTY",
                "READY",
                "videos/21/video.m4s",
                "bilibili")));
        when(aiProviders.isLlmVisionSpriteEnabled()).thenReturn(false);
        assertThatThrownBy(() -> svc.redoVideo(21L, "summary"))
                .isInstanceOf(ApiException.class)
                .hasMessage("no_subtitles");

        when(aiProviders.isLlmVisionSpriteEnabled()).thenReturn(true);
        CreatedGroup redo = svc.redoVideo(21L, "summary");
        assertThat(redo.groupId()).isEqualTo(99L);

        // Silent video with EMPTY sprite is still blocked even when LLM vision is enabled
        when(videoRepo.findSubtitleStatuses(21L))
                .thenReturn(new SubtitleStatusRow("EMPTY", "EMPTY", "EMPTY"));
        assertThatThrownBy(() -> svc.createSummary(21L))
                .isInstanceOf(ApiException.class)
                .hasMessage("no_subtitles");
    }

    @Test
    void extractorRpcClientCallsGoEndpointsAndAvatarEncoderWorks() throws Exception {
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        try {
            server.createContext("/internal/extract/preview", ex -> {
                byte[] ok = """
                        {"platform":"bilibili","items":[{"source_url":"https://www.bilibili.com/video/BV1xx411c7mD","source_key":"BV1xx411c7mD","title":"Demo","part_title":"","duration_sec":100,"cover_url":""}]}"""
                        .getBytes(StandardCharsets.UTF_8);
                ex.sendResponseHeaders(200, ok.length);
                try (OutputStream os = ex.getResponseBody()) {
                    os.write(ok);
                }
            });
            server.createContext("/internal/extract/meta", ex -> {
                byte[] ok = """
                        {"platform":"bilibili","canonical_url":"https://www.bilibili.com/video/BV1xx411c7mD","source_key":"BV1xx411c7mD:123","fetch_payload":{"platform":"bilibili","external_id":"BV1xx411c7mD","part_id":"123","page_no":1},"meta":{"part_id":"123","title":"Demo","part_title":"","description":"Desc","duration_sec":100,"pub_time":"2026-01-01T00:00:00Z","cover_url":"","tags":["a","b"],"owner_uid":"99","owner_name":"UP","owner_space_url":"https://space.bilibili.com/99","owner_avatar_url":""}}"""
                        .getBytes(StandardCharsets.UTF_8);
                ex.sendResponseHeaders(200, ok.length);
                try (OutputStream os = ex.getResponseBody()) {
                    os.write(ok);
                }
            });
            server.start();

            UpseekProperties props = new UpseekProperties();
            props.getExtractor().setUrl("http://127.0.0.1:" + server.getAddress().getPort());
            ExtractorRpcClient client = new ExtractorRpcClient(props, mock(SysConfigService.class), mapper);

            PreviewRpcResult prev = client.preview("https://www.bilibili.com/video/BV1xx411c7mD", 20);
            assertThat(prev.platform()).isEqualTo("bilibili");
            assertThat(prev.items()).hasSize(1);

            MetaRpcResult meta = client.fetchMeta("https://www.bilibili.com/video/BV1xx411c7mD");
            assertThat(meta.sourceKey()).isEqualTo("BV1xx411c7mD:123");
            assertThat(meta.meta().ownerUid()).isEqualTo("99");
            assertThat(meta.meta().pubTime()).isEqualTo(Instant.parse("2026-01-01T00:00:00Z"));
        } finally {
            server.stop(0);
        }

        // Verify friendly error mapping & WebP avatar encoder
        assertThat(ExtractorRpcClient.friendlyExtractorDetail("bilibili -352 risk")).contains("SESSDATA");

        BufferedImage img = new BufferedImage(512, 512, BufferedImage.TYPE_INT_RGB);
        ByteArrayOutputStream png = new ByteArrayOutputStream();
        ImageIO.write(img, "png", png);
        AvatarWebpEncoder encoder = new AvatarWebpEncoder();
        byte[] webp = encoder.encodeThumbnailWebp(png.toByteArray());
        assertThat(webp).isNotNull();
        assertThat(webp.length).isGreaterThan(12);
        assertThat(new String(webp, 0, 4)).isEqualTo("RIFF");
        assertThat(new String(webp, 8, 4)).isEqualTo("WEBP");
    }

    @Test
    void avatarEncoderSsrfGuardBlocksPrivateAndIpv6UlaAddresses() throws Exception {
        var method = AvatarWebpEncoder.class.getDeclaredMethod("isPublicAddress", java.net.InetAddress.class);
        method.setAccessible(true);

        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("127.0.0.1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("10.0.0.1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("100.64.0.1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("169.254.169.254"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("198.18.0.1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("::1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("fc00::1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("fd12:3456:789a::1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("fe80::1"))).isFalse();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("2001:db8::1"))).isFalse();

        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("93.184.216.34"))).isTrue();
        assertThat((boolean) method.invoke(null, java.net.InetAddress.getByName("2606:2800:220:1::1"))).isTrue();
    }
}

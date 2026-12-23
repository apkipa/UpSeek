package com.upseek.search;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.assertj.core.api.Assertions.within;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;
import com.upseek.core.JsonCodec;
import com.upseek.search.SearchModels.HitView;
import com.upseek.search.SearchModels.SubtitleDoc;
import com.upseek.search.SearchModels.SubtitleSegment;
import com.upseek.search.SubtitleReranker.CreatorScore;
import com.upseek.search.SubtitleReranker.Fragment;
import com.upseek.search.SubtitleReranker.ScoredHit;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import java.awt.image.BufferedImage;
import java.io.ByteArrayOutputStream;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.charset.StandardCharsets;
import java.util.Base64;
import java.util.List;
import java.util.concurrent.atomic.AtomicInteger;
import javax.imageio.ImageIO;
import org.junit.jupiter.api.Test;

class SearchTest {

    private final ObjectMapper mapper = new JsonCodec().objectMapper();

    @Test
    void subtitleNormMatchesGoRules() {
        assertThat(SubtitleNorm.normalize("繁體開發 C++ 與 Node.js 3.14！"))
                .isEqualTo("繁体开发c++与node.js 3.14");
        assertThat(SubtitleNorm.normalize("  Hello，World  ")).isEqualTo("hello world");
        assertThat(SubtitleNorm.normalize("“你好”「世界」")).isEqualTo("你好世界");
        assertThat(SubtitleNorm.splitTerms("量子 計算")).containsExactly("量子", "计算");
        assertThat(SubtitleNorm.splitMetaTerms("https://www.bilibili.com/video/BV1xx411c7mD?p=2&spm_id=foo"))
                .containsExactly("bv1xx411c7md?p=2");
    }

    @Test
    void buildDocAndRerankerProduceAccurateHitsAndSnippets() {
        List<SubtitleSegment> segs = List.of(
                new SubtitleSegment(0, 2000, "S1", "今天我们来讲解一下"),
                new SubtitleSegment(2100, 4500, "S1", "量子计算机的核心原理"),
                new SubtitleSegment(10000, 12000, "S2", "另一段无关的闲聊"));
        SubtitleDoc doc = SubtitleNorm.buildDoc(42L, "asr", segs);
        assertThat(doc.anchors()).hasSize(3);
        assertThat(doc.normSeq()).contains("\0"); // silence > 2000ms inserts NUL padding

        List<String> terms = SubtitleNorm.splitTerms("量子 计算机");
        List<Fragment> frags = SubtitleReranker.findFragments(terms, doc.normSeq(), SubtitleReranker.UNIT_IDF);
        assertThat(frags).isNotEmpty();

        List<ScoredHit> hits = SubtitleReranker.scoreWindows(frags, terms, SubtitleReranker.UNIT_IDF);
        assertThat(hits).hasSize(1);
        assertThat(hits.get(0).score()).isCloseTo(1.0, within(0.05));

        HitView view = SubtitleReranker.toView(doc, hits.get(0));
        assertThat(view).isNotNull();
        assertThat(view.startSec()).isCloseTo(2.1, within(1e-6));
        assertThat(view.endSec()).isCloseTo(4.5, within(1e-6));
        assertThat(view.snippet()).isEqualTo("今天我们来讲解一下 量子计算机的核心原理 另一段无关的闲聊");
        assertThat(view.snippet().substring(
                        view.snippet().offsetByCodePoints(0, view.hlStart()),
                        view.snippet().offsetByCodePoints(0, view.hlEnd())))
                .isEqualTo("量子计算机的核心原理");
    }

    @Test
    void snippetWindowSeparatesUnpunctuatedCuesAndTruncatesOnCueBoundaries() {
        // Unpunctuated CJK cues get single-space boundaries; highlight stays exact.
        SubtitleDoc cjkDoc = SubtitleNorm.buildDoc(1L, "asr", List.of(
                new SubtitleSegment(0, 1000, "", "前面铺垫"),
                new SubtitleSegment(1000, 2000, "", "今天聊聊"),
                new SubtitleSegment(2000, 3000, "", "深度学习"),
                new SubtitleSegment(3000, 4000, "", "后面总结")));
        SubtitleReranker.SnippetResult r1 = SubtitleReranker.snippetWindow(cjkDoc, 1, 2);
        assertThat(r1.text()).isEqualTo("前面铺垫 今天聊聊 深度学习 后面总结");
        assertThat(r1.text().substring(
                        r1.text().offsetByCodePoints(0, r1.hlStart()),
                        r1.text().offsetByCodePoints(0, r1.hlEnd())))
                .isEqualTo("今天聊聊 深度学习");

        // Punctuated CJK cues keep natural spacing without extra spaces after fullwidth punctuation.
        SubtitleDoc punctDoc = SubtitleNorm.buildDoc(2L, "cc", List.of(
                new SubtitleSegment(0, 1000, "", "前面铺垫。"),
                new SubtitleSegment(1000, 2000, "", "今天聊聊，"),
                new SubtitleSegment(2000, 3000, "", "深度学习！"),
                new SubtitleSegment(3000, 4000, "", "后面总结。")));
        SubtitleReranker.SnippetResult r2 = SubtitleReranker.snippetWindow(punctDoc, 1, 2);
        assertThat(r2.text()).isEqualTo("前面铺垫。今天聊聊，深度学习！后面总结。");
        assertThat(r2.text().substring(
                        r2.text().offsetByCodePoints(0, r2.hlStart()),
                        r2.text().offsetByCodePoints(0, r2.hlEnd())))
                .isEqualTo("今天聊聊，深度学习！");

        // Long context stops on whole-cue boundaries with ellipsis instead of slicing words mid-cue.
        List<SubtitleSegment> longSegs = new java.util.ArrayList<>();
        for (int i = 0; i < 10; i++) {
            longSegs.add(new SubtitleSegment(i * 1000L, (i + 1) * 1000L, "", "前文第" + i + "句完整台词内容"));
        }
        longSegs.add(new SubtitleSegment(10000L, 11000L, "", "命中核心台词"));
        for (int i = 0; i < 10; i++) {
            longSegs.add(new SubtitleSegment((11 + i) * 1000L, (12 + i) * 1000L, "", "后文第" + i + "句完整台词内容"));
        }
        SubtitleDoc longDoc = SubtitleNorm.buildDoc(3L, "asr", longSegs);
        SubtitleReranker.SnippetResult r3 = SubtitleReranker.snippetWindow(longDoc, 10, 10);
        assertThat(r3.text()).startsWith("…前文第");
        assertThat(r3.text()).endsWith("完整台词内容…");
        assertThat(r3.text().substring(
                        r3.text().offsetByCodePoints(0, r3.hlStart()),
                        r3.text().offsetByCodePoints(0, r3.hlEnd())))
                .isEqualTo("命中核心台词");

        // Single overlong neighbor cue falls back to SNIPPET_RUNES slice with ellipsis.
        String giant = "一".repeat(120);
        SubtitleDoc giantDoc = SubtitleNorm.buildDoc(4L, "asr", List.of(
                new SubtitleSegment(0, 1000, "", giant),
                new SubtitleSegment(1000, 2000, "", "命中"),
                new SubtitleSegment(2000, 3000, "", giant)));
        SubtitleReranker.SnippetResult r4 = SubtitleReranker.snippetWindow(giantDoc, 1, 1);
        assertThat(r4.text()).startsWith("…" + "一".repeat(SubtitleReranker.SNIPPET_RUNES) + " 命中 ");
        assertThat(r4.text()).endsWith("一".repeat(SubtitleReranker.SNIPPET_RUNES) + "…");
    }

    @Test
    void creatorAndVideoFusionScoresMatchFormula() {
        List<String> terms = SubtitleNorm.splitTerms("影视飓风");
        CreatorScore exact = SubtitleReranker.scoreCreatorMatch(terms, "影视飓风", "946974", SubtitleReranker.UNIT_IDF);
        CreatorScore diluted =
                SubtitleReranker.scoreCreatorMatch(terms, "影视飓风官方备用大号频道", "123", SubtitleReranker.UNIT_IDF);
        assertThat(exact.raw()).isCloseTo(1.0, within(1e-6));
        assertThat(exact.score()).isCloseTo(1.40, within(1e-6));
        assertThat(exact.score()).isGreaterThan(diluted.score());

        double idOnly = SubtitleReranker.fuseVideoScore(true, 0.0, 0.0, 0.0, 0);
        double idPlusTitle = SubtitleReranker.fuseVideoScore(true, 1.0, 0.0, 0.0, 0);
        assertThat(idOnly).isCloseTo(1.50, within(1e-6));
        assertThat(idPlusTitle).isCloseTo(1.50 + 0.20 * 1.15, within(1e-6));
    }

    @Test
    void visualEmbedClientHandlesImagePrepBase64AndOpenAiFallback() throws Exception {
        VisualEmbedClient client = new VisualEmbedClient(mapper);

        // Create an 800x400 PNG and verify downscaling to 640x320 JPEG data URI
        BufferedImage img = new BufferedImage(800, 400, BufferedImage.TYPE_INT_RGB);
        ByteArrayOutputStream baos = new ByteArrayOutputStream();
        ImageIO.write(img, "png", baos);
        String dataUri = "data:image/png;base64," + Base64.getEncoder().encodeToString(baos.toByteArray());
        byte[] decoded = client.decodeQueryImage(dataUri);
        String prepared = client.prepareQueryImage(decoded);
        assertThat(prepared).startsWith("data:image/jpeg;base64,");

        // Verify openai_compat base64 -> float fallback on 422
        AtomicInteger calls = new AtomicInteger();
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        try {
            server.createContext("/v1/embeddings", ex -> {
                String body = new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
                int n = calls.incrementAndGet();
                if (n == 1 && body.contains("\"base64\"")) {
                    byte[] err = "{\"error\":\"base64 unsupported\"}".getBytes(StandardCharsets.UTF_8);
                    ex.sendResponseHeaders(422, err.length);
                    try (OutputStream os = ex.getResponseBody()) {
                        os.write(err);
                    }
                    return;
                }
                byte[] ok = "{\"data\":[{\"index\":0,\"embedding\":[0.25,0.5,-0.75,1.0]}]}"
                        .getBytes(StandardCharsets.UTF_8);
                ex.sendResponseHeaders(200, ok.length);
                try (OutputStream os = ex.getResponseBody()) {
                    os.write(ok);
                }
            });
            server.start();
            String endpoint = "http://127.0.0.1:" + server.getAddress().getPort();
            ResolvedModel model = new ResolvedModel(
                    "test", AiProviderService.DRIVER_OPENAI_COMPAT, endpoint, "sk-123", "embed-v1", 4, 32, false);
            float[] vec = client.embedText(model, "a cat");
            assertThat(calls.get()).isEqualTo(2);
            assertThat(vec).containsExactly(0.25f, 0.5f, -0.75f, 1.0f);
        } finally {
            server.stop(0);
        }

        // Verify NaN and non-numeric rejection in embeddings
        ByteBuffer nanBuf = ByteBuffer.allocate(8).order(ByteOrder.LITTLE_ENDIAN);
        nanBuf.putFloat(1.0f);
        nanBuf.putFloat(Float.NaN);
        String nanJson = "\"" + Base64.getEncoder().encodeToString(nanBuf.array()) + "\"";
        assertThatThrownBy(() -> VisualEmbedClient.decodeEmbeddingField(mapper.readTree(nanJson)))
                .isInstanceOf(IllegalStateException.class)
                .hasMessageContaining("non-finite");
        assertThatThrownBy(() -> VisualEmbedClient.decodeEmbeddingField(mapper.readTree("[0.25,\"bad\",0.5]")))
                .isInstanceOf(IllegalStateException.class)
                .hasMessageContaining("non-numeric");

        // Verify little-endian float32 Redis cache round-trip
        float[] orig = {0.1f, -2.5f, 3.25f};
        byte[] encoded = VisualSearchService.encodeEmbedding(orig);
        assertThat(VisualSearchService.decodeEmbedding(encoded, 3)).containsExactly(orig);
    }

    @Test
    void visualSearchSingleflightUnwrapsRuntimeExceptionsForFollowers() throws Exception {
        AiProviderService ai = org.mockito.Mockito.mock(AiProviderService.class);
        com.upseek.system.config.SysConfigService cfg =
                org.mockito.Mockito.mock(com.upseek.system.config.SysConfigService.class);
        VisualEmbedClient embed = org.mockito.Mockito.mock(VisualEmbedClient.class);
        org.mockito.Mockito.when(ai.resolveVisual(null))
                .thenReturn(new ResolvedModel("sp", "local_python", "http://127.0.0.1:8102", "", "m", 4, 32, false));
        org.mockito.Mockito.when(cfg.getJson(org.mockito.Mockito.anyString())).thenReturn(java.util.Optional.empty());

        java.util.concurrent.CountDownLatch entered = new java.util.concurrent.CountDownLatch(1);
        java.util.concurrent.CountDownLatch release = new java.util.concurrent.CountDownLatch(1);
        org.mockito.Mockito.when(embed.embedText(org.mockito.Mockito.any(), org.mockito.Mockito.anyString()))
                .thenAnswer(inv -> {
                    entered.countDown();
                    release.await(5, java.util.concurrent.TimeUnit.SECONDS);
                    throw new com.upseek.core.ApiException(502, "embed_upstream_failed");
                });

        VisualSearchService svc = new VisualSearchService(
                org.mockito.Mockito.mock(QdrantGateway.class),
                embed,
                org.mockito.Mockito.mock(SearchService.class),
                null,
                null,
                cfg,
                ai,
                mapper);
        SearchModels.VisualRequest req = new SearchModels.VisualRequest("sunset", "", null, 1);

        java.util.concurrent.ExecutorService pool = java.util.concurrent.Executors.newFixedThreadPool(2);
        try {
            java.util.concurrent.Future<?> leader = pool.submit(() -> svc.query(req));
            assertThat(entered.await(5, java.util.concurrent.TimeUnit.SECONDS)).isTrue();
            java.util.concurrent.Future<?> follower = pool.submit(() -> svc.query(req));
            Thread.sleep(50);
            release.countDown();

            assertThatThrownBy(leader::get)
                    .hasCauseInstanceOf(com.upseek.core.ApiException.class)
                    .getCause()
                    .extracting("errorCode")
                    .isEqualTo("embed_upstream_failed");
            assertThatThrownBy(follower::get)
                    .hasCauseInstanceOf(com.upseek.core.ApiException.class)
                    .getCause()
                    .extracting("errorCode")
                    .isEqualTo("embed_upstream_failed");
        } finally {
            pool.shutdownNow();
        }
    }

    @Test
    @SuppressWarnings("unchecked")
    void esIndexNamingAndSingleBulkDelete() throws Exception {
        assertThat(EsIndexService.INDEX_META).isEqualTo("upseek_video_meta_v" + SubtitleNorm.CURRENT_NORM_VERSION);
        assertThat(EsIndexService.INDEX_SUBTITLE)
                .isEqualTo("upseek_subtitle_track_v" + SubtitleNorm.CURRENT_NORM_VERSION);

        var es = org.mockito.Mockito.mock(co.elastic.clients.elasticsearch.ElasticsearchClient.class);
        var resp = org.mockito.Mockito.mock(co.elastic.clients.elasticsearch.core.BulkResponse.class);
        org.mockito.Mockito.when(resp.errors()).thenReturn(false);

        var captured = new java.util.concurrent.atomic.AtomicReference<
                co.elastic.clients.elasticsearch.core.BulkRequest>();
        org.mockito.Mockito.when(es.bulk(
                        org.mockito.ArgumentMatchers.<java.util.function.Function<
                                co.elastic.clients.elasticsearch.core.BulkRequest.Builder,
                                co.elastic.clients.util.ObjectBuilder<
                                        co.elastic.clients.elasticsearch.core.BulkRequest>>>any()))
                .thenAnswer(inv -> {
                    java.util.function.Function<
                                    co.elastic.clients.elasticsearch.core.BulkRequest.Builder,
                                    co.elastic.clients.util.ObjectBuilder<
                                            co.elastic.clients.elasticsearch.core.BulkRequest>>
                            fn = inv.getArgument(0);
                    captured.set(fn.apply(new co.elastic.clients.elasticsearch.core.BulkRequest.Builder()).build());
                    return resp;
                });

        EsIndexService svc = new EsIndexService(
                es,
                org.mockito.Mockito.mock(com.upseek.dal.mapper.VideoItemMapper.class),
                org.mockito.Mockito.mock(com.upseek.dal.repo.VideoRepository.class),
                org.mockito.Mockito.mock(com.upseek.storage.S3StorageService.class),
                mapper);
        svc.deleteVideo(42L);

        var req = captured.get();
        assertThat(req).isNotNull();
        assertThat(req.refresh()).isEqualTo(co.elastic.clients.elasticsearch._types.Refresh.True);
        assertThat(req.operations()).hasSize(3);
        assertThat(req.operations().get(0).delete().index()).isEqualTo(EsIndexService.INDEX_META);
        assertThat(req.operations().get(0).delete().id()).isEqualTo("42");
        assertThat(req.operations().get(1).delete().index()).isEqualTo(EsIndexService.INDEX_SUBTITLE);
        assertThat(req.operations().get(1).delete().id()).isEqualTo("42:cc");
        assertThat(req.operations().get(2).delete().index()).isEqualTo(EsIndexService.INDEX_SUBTITLE);
        assertThat(req.operations().get(2).delete().id()).isEqualTo("42:asr");
    }
}

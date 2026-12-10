package com.upseek.pipeline;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.JsonCodec;
import com.upseek.dal.entity.VideoTaskEntity;
import com.upseek.dal.mapper.VideoTaskMapper;
import com.upseek.dal.repo.CreatorRepository;
import com.upseek.dal.repo.TaskRepository;
import com.upseek.dal.repo.VideoRepository;
import com.upseek.pipeline.mq.MqMessages;
import com.upseek.pipeline.mq.MqMessages.DoneMessage;
import com.upseek.pipeline.mq.MqMessages.DoneResult;
import com.upseek.pipeline.mq.MqMessages.EventMessage;
import com.upseek.pipeline.mq.MqMessages.ModelSpec;
import com.upseek.pipeline.mq.MqMessages.OutKeys;
import com.upseek.pipeline.mq.MqMessages.VisualClusterPoint;
import com.upseek.pipeline.mq.MqMessages.VisualInterval;
import com.upseek.pipeline.mq.MqMessages.WorkMessage;
import com.upseek.pipeline.mq.MqPublisher;
import com.upseek.pipeline.mq.UvisCodec;
import com.upseek.pipeline.mq.UvisCodec.DecodedVisualPoints;
import com.upseek.pipeline.orchestrator.OrchestratorService;
import com.upseek.pipeline.task.SseEventBus;
import com.upseek.pipeline.task.SseEventBus.Subscription;
import com.upseek.pipeline.task.TaskConstants;
import com.upseek.pipeline.task.TaskDag;
import com.upseek.pipeline.task.TaskDag.RetryPayload;
import com.upseek.pipeline.task.TaskLiveStore;
import com.upseek.search.EsIndexService;
import com.upseek.search.QdrantGateway;
import com.upseek.storage.ObjGcService;
import com.upseek.storage.S3StorageService;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.SysConfigService;
import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.util.List;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.transaction.support.TransactionTemplate;

class PipelineTest {

    private final ObjectMapper mapper = new JsonCodec().objectMapper();

    @Test
    void uvisCodecMatchesBinarySpecAndEnforcesLimits() throws Exception {
        List<VisualClusterPoint> pts = List.of(
                new VisualClusterPoint(
                        "",
                        new float[] {0.5f, -0.25f, 1.0f},
                        4,
                        12.5,
                        List.of(new VisualInterval(10.0, 15.0), new VisualInterval(20.0, 22.0))),
                new VisualClusterPoint(
                        "",
                        new float[] {0.0f, 1.0f, -0.5f},
                        1,
                        45.0,
                        List.of(new VisualInterval(44.5, 45.5))));

        ByteArrayOutputStream baos = new ByteArrayOutputStream();
        UvisCodec.writeVisualPoints(baos, pts, 3);
        byte[] bytes = baos.toByteArray();

        // Golden header verification: 16B = "UVIS" + u16(1) + u16(0) + u32(2) + u32(3)
        assertThat(new String(bytes, 0, 4)).isEqualTo("UVIS");
        ByteBuffer hdr = ByteBuffer.wrap(bytes, 0, 16).order(ByteOrder.LITTLE_ENDIAN);
        assertThat(hdr.getShort(4)).isEqualTo((short) 1);
        assertThat(hdr.getShort(6)).isEqualTo((short) 0);
        assertThat(hdr.getInt(8)).isEqualTo(2);
        assertThat(hdr.getInt(12)).isEqualTo(3);

        DecodedVisualPoints decoded = UvisCodec.readVisualPoints(new ByteArrayInputStream(bytes), bytes.length);
        assertThat(decoded.dim()).isEqualTo(3);
        assertThat(decoded.points()).hasSize(2);
        assertThat(decoded.points().get(0).repSec()).isEqualTo(12.5);
        assertThat(decoded.points().get(0).frameCount()).isEqualTo(4);
        assertThat(decoded.points().get(0).intervals()).hasSize(2);
        assertThat(decoded.points().get(0).vector()).containsExactly(0.5f, -0.25f, 1.0f);

        // Enforce byte limit
        assertThatThrownBy(() -> UvisCodec.readVisualPoints(new ByteArrayInputStream(bytes), bytes.length - 1))
                .isInstanceOf(IllegalArgumentException.class)
                .hasMessageContaining("exceeds");

        // Reject trailing bytes
        byte[] withTrail = new byte[bytes.length + 1];
        System.arraycopy(bytes, 0, withTrail, 0, bytes.length);
        assertThatThrownBy(() -> UvisCodec.readVisualPoints(new ByteArrayInputStream(withTrail), 0))
                .isInstanceOf(IllegalArgumentException.class)
                .hasMessageContaining("trailing");

        // Reject zero dim with count > 0
        byte[] badDim = new byte[16];
        ByteBuffer bd = ByteBuffer.wrap(badDim).order(ByteOrder.LITTLE_ENDIAN);
        bd.put("UVIS".getBytes());
        bd.putShort((short) 1);
        bd.putShort((short) 0);
        bd.putInt(1);
        bd.putInt(0);
        assertThatThrownBy(() -> UvisCodec.readVisualPoints(new ByteArrayInputStream(badDim), 1024))
                .isInstanceOf(IllegalArgumentException.class)
                .hasMessageContaining("zero dimension");

        // Reject NaN vector values
        assertThatThrownBy(() -> UvisCodec.writeVisualPoints(
                        new ByteArrayOutputStream(),
                        List.of(new VisualClusterPoint("", new float[] {Float.NaN}, 1, 1.0, List.of())),
                        1))
                .isInstanceOf(IllegalArgumentException.class)
                .hasMessageContaining("non-finite");
    }

    @Test
    void workMessageAndDoneMessageSerializeGoCompatibleJson() throws Exception {
        WorkMessage wm = new WorkMessage(
                "trace123",
                10L,
                100L,
                TaskConstants.TYPE_ASR,
                101L,
                2L,
                5L,
                MqMessages.TAG_ASR,
                0,
                "",
                "bilibili",
                null,
                "",
                "videos/10/video_a.m4s",
                "videos/10/audio_a.m4s",
                "",
                "",
                "",
                "",
                new OutKeys("", "", "", "", "", "videos/10/asr_tok.json", "", ""),
                "UP",
                "Title",
                "",
                "",
                120,
                0L,
                List.of("UP", "tag1"),
                new ModelSpec("moss_transcribe", "local_python", "http://127.0.0.1:8101", "", "", 0, 0, false),
                null,
                null,
                null);
        JsonNode node = mapper.readTree(mapper.writeValueAsString(wm));
        assertThat(node.path("trace_id").asText()).isEqualTo("trace123");
        assertThat(node.path("video_item_id").asLong()).isEqualTo(10L);
        assertThat(node.path("dispatch_gen").asLong()).isEqualTo(2L);
        assertThat(node.path("out").path("asr").asText()).isEqualTo("videos/10/asr_tok.json");
        assertThat(node.path("out").has("video")).isFalse();
        assertThat(node.path("model_spec").path("endpoint").asText()).isEqualTo("http://127.0.0.1:8101");

        String goDoneJson = """
                {"video_item_id":10,"task_id":101,"dispatch_gen":2,"task_type":"ASR","result":{"asr_key":"videos/10/asr_tok.json"}}""";
        DoneMessage dm = mapper.readValue(goDoneJson, DoneMessage.class);
        assertThat(dm.taskId()).isEqualTo(101L);
        assertThat(dm.dispatchGen()).isEqualTo(2L);
        assertThat(dm.safeResult().asrKey()).isEqualTo("videos/10/asr_tok.json");
    }

    @Test
    void retryPayloadAdvancesDispatchGenAndFencesStaleEventsAndDone() {
        VideoTaskMapper taskMapper = mock(VideoTaskMapper.class);
        CreatorRepository creatorRepo = mock(CreatorRepository.class);
        VideoRepository videoRepo = mock(VideoRepository.class);
        TaskRepository taskRepo = mock(TaskRepository.class);
        TransactionTemplate tx = mock(TransactionTemplate.class);
        SysConfigService cfg = mock(SysConfigService.class);
        AiProviderService ai = mock(AiProviderService.class);
        S3StorageService storage = mock(S3StorageService.class);
        ObjGcService objGc = mock(ObjGcService.class);
        MqPublisher publisher = mock(MqPublisher.class);
        EsIndexService es = mock(EsIndexService.class);
        QdrantGateway qdrant = mock(QdrantGateway.class);
        TaskLiveStore live = mock(TaskLiveStore.class);
        @SuppressWarnings("unchecked")
        ObjectProvider<org.springframework.data.redis.listener.RedisMessageListenerContainer> provider =
                mock(ObjectProvider.class);
        SseEventBus bus = new SseEventBus(null, provider, null);

        TaskDag dag = new TaskDag(taskMapper, videoRepo, taskRepo, cfg, ai, mapper);
        RetryPayload rp = dag.prepareRetryPayload(
                "{\"dispatch_gen\":2,\"space\":\"wemm\",\"out_keys\":{\"asr\":\"videos/1/asr_old.json\"}}");
        assertThat(dag.extractDispatchGen(rp.cleanedJson())).isEqualTo(3L);
        assertThat(dag.extractOutKeys(rp.cleanedJson()).all()).isEmpty();
        assertThat(rp.oldOutKeys()).containsExactly("videos/1/asr_old.json");
        assertThat(rp.oldGen()).isEqualTo(2L);

        OrchestratorService orch = new OrchestratorService(
                taskMapper, creatorRepo, videoRepo, taskRepo, tx, dag, storage, objGc, publisher, es, qdrant, cfg, ai, live, bus, mapper);

        VideoTaskEntity activeRow = new VideoTaskEntity();
        activeRow.setId(55L);
        activeRow.setVideoItemId(9L);
        activeRow.setGroupId(50L);
        activeRow.setTaskType(TaskConstants.TYPE_ASR);
        activeRow.setStatus(TaskConstants.STATUS_PENDING);
        activeRow.setPayloadJson("{\"dispatch_gen\":3}");
        when(taskMapper.selectById(55L)).thenReturn(activeRow);

        // Stale gen=2 event must be ignored, write stop tombstone for gen=2, and NOT update DB
        orch.handleEvent(new EventMessage(9L, 50L, 55L, 2L, TaskConstants.TYPE_ASR, "start", 0, 10, "p", "info", ""));
        verify(taskRepo, never()).markEventStart(any(Long.class), any(Long.class));
        verify(storage).putBytes(eq("tmp/cancel/55/2"), any(byte[].class), eq("text/plain"));

        // Stale gen=2 DoneMessage must expedite written keys, clean tmp, write tombstone, and NOT commit tx
        DoneResult res = new DoneResult(
                null, "", "", "", "", "", "", "", "videos/9/asr_old.json", "", "", "", 0, "", 0);
        orch.close(new DoneMessage(9L, 55L, 2L, TaskConstants.TYPE_ASR, "", res));
        verify(objGc).expedite(eq(List.of("videos/9/asr_old.json")));
        verify(storage).deleteTmpPrefix("tmp/55/2/");
        verify(tx, never()).execute(any());

        // Verify SSE local fan-out, active connection tracking (idempotent close),
        // SubscriptionListener reconnect self-heal, and ContextClosedEvent graceful wake-up
        io.micrometer.core.instrument.simple.SimpleMeterRegistry meterReg =
                new io.micrometer.core.instrument.simple.SimpleMeterRegistry();
        @SuppressWarnings("unchecked")
        ObjectProvider<io.micrometer.core.instrument.MeterRegistry> meterProvider = mock(ObjectProvider.class);
        when(meterProvider.getIfAvailable()).thenReturn(meterReg);
        SseEventBus instrumentedBus = new SseEventBus(null, provider, meterProvider);

        try (Subscription sVideo = instrumentedBus.subscribe(9L);
                Subscription sOther = instrumentedBus.subscribe(10L);
                Subscription sGlobal = instrumentedBus.subscribe(0L)) {
            assertThat(instrumentedBus.activeConnectionCount()).isEqualTo(3);
            instrumentedBus.publish(9L);
            assertThat(sVideo.signals().poll()).isEqualTo(Boolean.TRUE);
            assertThat(sGlobal.signals().poll()).isEqualTo(Boolean.TRUE);
            assertThat(sOther.signals().poll()).isNull();

            // Initial SUBSCRIBE confirmation must NOT trigger reconnect self-heal or counter
            instrumentedBus.onChannelSubscribed();
            assertThat(sVideo.signals().poll()).isNull();
            assertThat(sOther.signals().poll()).isNull();
            assertThat(meterReg.find("upseek.pubsub.reconnects").counter()).isNull();

            // Subsequent SUBSCRIBE confirmation (after reconnect) wakes all subscribers + increments counter
            instrumentedBus.onChannelSubscribed();
            assertThat(sVideo.signals().poll()).isEqualTo(Boolean.TRUE);
            assertThat(sOther.signals().poll()).isEqualTo(Boolean.TRUE);
            assertThat(sGlobal.signals().poll()).isEqualTo(Boolean.TRUE);
            assertThat(meterReg.get("upseek.pubsub.reconnects").tag("channel", SseEventBus.CHANNEL).counter().count())
                    .isEqualTo(1.0);

            // ContextClosedEvent immediately marks shutdown and signals FALSE so SSE exits before Tomcat drains
            assertThat(instrumentedBus.isShuttingDown()).isFalse();
            instrumentedBus.onContextClosed();
            assertThat(instrumentedBus.isShuttingDown()).isTrue();
            assertThat(sVideo.signals().poll()).isEqualTo(Boolean.FALSE);
            assertThat(sOther.signals().poll()).isEqualTo(Boolean.FALSE);
            assertThat(sGlobal.signals().poll()).isEqualTo(Boolean.FALSE);

            // Double-closing a subscription must not double-decrement activeConnections
            sOther.close();
            sOther.close();
            assertThat(instrumentedBus.activeConnectionCount()).isEqualTo(2);
        }
        assertThat(instrumentedBus.activeConnectionCount()).isEqualTo(0);
    }

    @Test
    void closeExpeditesUnpinnedWrittenKeysWhenRejectedInsideSettlementTx() {
        VideoTaskMapper taskMapper = mock(VideoTaskMapper.class);
        CreatorRepository creatorRepo = mock(CreatorRepository.class);
        VideoRepository videoRepo = mock(VideoRepository.class);
        TaskRepository taskRepo = mock(TaskRepository.class);
        TransactionTemplate tx = mock(TransactionTemplate.class);
        SysConfigService cfg = mock(SysConfigService.class);
        AiProviderService ai = mock(AiProviderService.class);
        S3StorageService storage = mock(S3StorageService.class);
        ObjGcService objGc = mock(ObjGcService.class);
        MqPublisher publisher = mock(MqPublisher.class);
        EsIndexService es = mock(EsIndexService.class);
        QdrantGateway qdrant = mock(QdrantGateway.class);
        TaskLiveStore live = mock(TaskLiveStore.class);
        @SuppressWarnings("unchecked")
        ObjectProvider<org.springframework.data.redis.listener.RedisMessageListenerContainer> provider =
                mock(ObjectProvider.class);
        SseEventBus bus = new SseEventBus(null, provider, null);
        TaskDag dag = new TaskDag(taskMapper, videoRepo, taskRepo, cfg, ai, mapper);

        // Pre-tx row has no pinned out_keys yet, but locked row inside tx has pinned out_keys
        VideoTaskEntity preRow = new VideoTaskEntity();
        preRow.setId(88L);
        preRow.setVideoItemId(12L);
        preRow.setGroupId(80L);
        preRow.setTaskType(TaskConstants.TYPE_ASR);
        preRow.setStatus(TaskConstants.STATUS_RUNNING);
        preRow.setPayloadJson("{\"dispatch_gen\":1}");

        VideoTaskEntity lockedRow = new VideoTaskEntity();
        lockedRow.setId(88L);
        lockedRow.setVideoItemId(12L);
        lockedRow.setGroupId(80L);
        lockedRow.setTaskType(TaskConstants.TYPE_ASR);
        lockedRow.setStatus(TaskConstants.STATUS_RUNNING);
        lockedRow.setPayloadJson("{\"dispatch_gen\":1,\"out_keys\":{\"asr\":\"videos/12/asr_pinned.json\"}}");

        when(taskMapper.selectById(88L)).thenReturn(preRow);
        when(videoRepo.lockVideoIfPresent(12L)).thenReturn(true);
        when(taskMapper.selectByIdForUpdate(88L)).thenReturn(lockedRow);
        when(tx.execute(any())).thenAnswer(inv -> {
            org.springframework.transaction.support.TransactionCallback<?> cb = inv.getArgument(0);
            return cb.doInTransaction(null);
        });

        OrchestratorService orch = new OrchestratorService(
                taskMapper, creatorRepo, videoRepo, taskRepo, tx, dag, storage, objGc, publisher, es, qdrant, cfg, ai, live, bus, mapper);

        DoneResult unpinnedRes = new DoneResult(
                null, "", "", "", "", "", "", "", "videos/12/asr_rogue.json", "", "", "", 0, "", 0);
        orch.close(new DoneMessage(12L, 88L, 1L, TaskConstants.TYPE_ASR, "", unpinnedRes));

        // Even though lockedRow is still RUNNING with matching dispatch_gen, rogue key MUST be expedited immediately
        verify(objGc).expedite(eq(List.of("videos/12/asr_rogue.json")));
        verify(storage).putBytes(eq("tmp/cancel/88/1"), any(byte[].class), eq("text/plain"));
    }
}

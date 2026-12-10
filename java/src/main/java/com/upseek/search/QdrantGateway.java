package com.upseek.search;

import static io.qdrant.client.ConditionFactory.match;
import static io.qdrant.client.ConditionFactory.matchKeyword;
import static io.qdrant.client.ConditionFactory.range;
import static io.qdrant.client.PointIdFactory.id;
import static io.qdrant.client.QueryFactory.nearest;
import static io.qdrant.client.ValueFactory.list;
import static io.qdrant.client.ValueFactory.value;
import static io.qdrant.client.VectorsFactory.vectors;
import static io.qdrant.client.WithPayloadSelectorFactory.enable;

import com.upseek.search.SearchModels.Filters;
import com.upseek.search.SearchModels.Interval;
import com.upseek.search.SearchModels.VisualFramePayload;
import io.grpc.Status;
import io.grpc.StatusRuntimeException;
import io.qdrant.client.QdrantClient;
import io.qdrant.client.grpc.Collections.CollectionInfo;
import io.qdrant.client.grpc.Collections.CreateCollection;
import io.qdrant.client.grpc.Collections.Datatype;
import io.qdrant.client.grpc.Collections.Distance;
import io.qdrant.client.grpc.Collections.PayloadSchemaType;
import io.qdrant.client.grpc.Collections.VectorParams;
import io.qdrant.client.grpc.Collections.VectorsConfig;
import io.qdrant.client.grpc.Common.Condition;
import io.qdrant.client.grpc.Common.Filter;
import io.qdrant.client.grpc.Common.Range;
import io.qdrant.client.grpc.JsonWithInt.Value;
import io.qdrant.client.grpc.Points.DeletePoints;
import io.qdrant.client.grpc.Points.PointStruct;
import io.qdrant.client.grpc.Points.PointsSelector;
import io.qdrant.client.grpc.Points.QueryPoints;
import io.qdrant.client.grpc.Points.ScoredPoint;
import io.qdrant.client.grpc.Points.UpsertPoints;
import java.time.Duration;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.ExecutionException;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.stereotype.Service;

/**
 * Qdrant 1.20 gRPC gateway for {@code visual_frames_<space>} collections.
 * Uses Turbo8 quantization + on_disk_payload + 4 payload indexes matching DESIGN_v2 §6.2.
 */
@Service
public class QdrantGateway {

    private static final int UPSERT_BATCH = 128;
    private static final Duration TIMEOUT = Duration.ofSeconds(60);
    private static final Logger log = LoggerFactory.getLogger(QdrantGateway.class);

    public record VisualPoint(UUID id, float[] vector, VisualFramePayload payload) {}

    public record ScoredFrame(double score, VisualFramePayload payload) {}

    private final QdrantClient client;

    public QdrantGateway(QdrantClient client) {
        this.client = client;
    }

    public static String collectionName(String space) {
        return "visual_frames_" + space;
    }

    public void ensureCollection(String space, int dim) {
        String name = collectionName(space);
        try {
            boolean exists = Boolean.TRUE.equals(client.collectionExistsAsync(name, TIMEOUT).get());
            if (exists) {
                CollectionInfo info = client.getCollectionInfoAsync(name, TIMEOUT).get();
                long existingDim = info.getConfig().getParams().getVectorsConfig().getParams().getSize();
                if (existingDim > 0 && existingDim != dim) {
                    throw new IllegalStateException(
                            "collection " + name + " has dim " + existingDim + ", want " + dim);
                }
                return;
            }
            CreateCollection create = CreateCollection.newBuilder()
                    .setCollectionName(name)
                    .setVectorsConfig(VectorsConfig.newBuilder()
                            .setParams(VectorParams.newBuilder()
                                    .setSize(dim)
                                    .setDistance(Distance.Cosine)
                                    .setDatatype(Datatype.Turbo8)
                                    .build())
                            .build())
                    .setOnDiskPayload(true)
                    .build();
            try {
                client.createCollectionAsync(create, TIMEOUT).get();
            } catch (Exception e) {
                if (e instanceof InterruptedException) {
                    Thread.currentThread().interrupt();
                }
                if (!isAlreadyExists(e)) {
                    throw e;
                }
                CollectionInfo info = client.getCollectionInfoAsync(name, TIMEOUT).get();
                long existingDim = info.getConfig().getParams().getVectorsConfig().getParams().getSize();
                if (existingDim > 0 && existingDim != dim) {
                    throw new IllegalStateException(
                            "collection " + name + " has dim " + existingDim + ", want " + dim);
                }
            }

            createPayloadIndex(name, "video_item_id", PayloadSchemaType.Integer);
            createPayloadIndex(name, "creator_id", PayloadSchemaType.Integer);
            createPayloadIndex(name, "platform", PayloadSchemaType.Keyword);
            createPayloadIndex(name, "pub_ts", PayloadSchemaType.Integer);
        } catch (IllegalStateException e) {
            throw e;
        } catch (Exception e) {
            if (e instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
            throw new IllegalStateException("ensureCollection " + name + " failed: " + rootMessage(e), e);
        }
    }

    private void createPayloadIndex(String collection, String field, PayloadSchemaType schema) throws Exception {
        client.createPayloadIndexAsync(collection, field, schema, null, true, null, TIMEOUT).get();
    }

    public void upsertPoints(String space, List<VisualPoint> points) {
        if (points == null || points.isEmpty()) {
            return;
        }
        String name = collectionName(space);
        for (int start = 0; start < points.size(); start += UPSERT_BATCH) {
            int end = Math.min(start + UPSERT_BATCH, points.size());
            List<PointStruct> batch = new ArrayList<>(end - start);
            for (int i = start; i < end; i++) {
                VisualPoint p = points.get(i);
                batch.add(PointStruct.newBuilder()
                        .setId(id(p.id()))
                        .setVectors(vectors(p.vector()))
                        .putAllPayload(toQdrantPayload(p.payload()))
                        .build());
            }
            try {
                client.upsertAsync(
                                UpsertPoints.newBuilder()
                                        .setCollectionName(name)
                                        .setWait(true)
                                        .addAllPoints(batch)
                                        .build(),
                                TIMEOUT)
                        .get();
            } catch (Exception e) {
                if (e instanceof InterruptedException) {
                    Thread.currentThread().interrupt();
                }
                throw new IllegalStateException("Qdrant upsert " + name + " failed: " + rootMessage(e), e);
            }
        }
    }

    public void deleteByVideoId(String space, long videoId) {
        String name = collectionName(space);
        Filter filter = Filter.newBuilder().addMust(match("video_item_id", videoId)).build();
        try {
            client.deleteAsync(
                            DeletePoints.newBuilder()
                                    .setCollectionName(name)
                                    .setWait(true)
                                    .setPoints(PointsSelector.newBuilder().setFilter(filter).build())
                                    .build(),
                            TIMEOUT)
                    .get();
        } catch (Exception e) {
            if (e instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
            if (isNotFound(e)) {
                return;
            }
            throw new IllegalStateException("Qdrant delete " + name + " failed: " + rootMessage(e), e);
        }
    }

    public List<ScoredFrame> query(String space, float[] queryVec, Filters filters, int limit) {
        String name = collectionName(space);
        int safeLimit = Math.max(1, limit);
        QueryPoints.Builder req = QueryPoints.newBuilder()
                .setCollectionName(name)
                .setQuery(nearest(queryVec))
                .setLimit(safeLimit)
                .setWithPayload(enable(true));

        Filter qFilter = buildFilter(filters);
        if (qFilter != null) {
            req.setFilter(qFilter);
        }

        List<ScoredPoint> points;
        try {
            points = client.queryAsync(req.build(), TIMEOUT).get();
        } catch (Exception e) {
            if (e instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
            if (isNotFound(e)) {
                return List.of();
            }
            throw new IllegalStateException("Qdrant query " + name + " failed: " + rootMessage(e), e);
        }

        List<ScoredFrame> out = new ArrayList<>(points.size());
        int malformed = 0;
        for (ScoredPoint sp : points) {
            VisualFramePayload pl = fromQdrantPayload(sp.getPayloadMap());
            if (pl == null || pl.videoItemId() <= 0) {
                malformed++;
                continue;
            }
            out.add(new ScoredFrame(sp.getScore(), pl));
        }
        if (malformed > 0) {
            log.warn("visual search: skipped malformed points malformed={} total={} space={}",
                    malformed, points.size(), space);
        }
        return out;
    }

    private static Filter buildFilter(Filters f) {
        if (f == null) {
            return null;
        }
        List<Condition> must = new ArrayList<>();
        if (f.videoItemId() != null) {
            must.add(match("video_item_id", f.videoItemId()));
        }
        if (f.creatorId() != null) {
            must.add(match("creator_id", f.creatorId()));
        }
        if (!f.safePlatform().isEmpty()) {
            must.add(matchKeyword("platform", f.safePlatform()));
        }
        if (f.fromUnix() != null || f.toUnix() != null) {
            Range.Builder rb = Range.newBuilder();
            if (f.fromUnix() != null) {
                rb.setGte(f.fromUnix());
            }
            if (f.toUnix() != null) {
                rb.setLte(f.toUnix());
            }
            must.add(range("pub_ts", rb.build()));
        }
        if (must.isEmpty()) {
            return null;
        }
        return Filter.newBuilder().addAllMust(must).build();
    }

    private static Map<String, Value> toQdrantPayload(VisualFramePayload p) {
        Map<String, Value> m = new LinkedHashMap<>();
        m.put("video_item_id", value(p.videoItemId()));
        m.put("creator_id", value(p.creatorId()));
        m.put("platform", value(p.platform() == null ? "" : p.platform()));
        m.put("pub_ts", value(p.pubTs()));
        m.put("frame_count", value((long) p.frameCount()));
        m.put("rep_sec", value(p.repSec()));
        List<Value> intervals = new ArrayList<>();
        if (p.intervals() != null) {
            for (Interval iv : p.intervals()) {
                intervals.add(value(Map.of(
                        "start_sec", value(iv.startSec()),
                        "end_sec", value(iv.endSec()))));
            }
        }
        m.put("intervals", list(intervals));
        return m;
    }

    private static VisualFramePayload fromQdrantPayload(Map<String, Value> map) {
        if (map == null || map.isEmpty()) {
            return null;
        }
        long videoItemId = asLong(map.get("video_item_id"));
        if (videoItemId <= 0) {
            return null;
        }
        long creatorId = asLong(map.get("creator_id"));
        String platform = map.containsKey("platform") ? map.get("platform").getStringValue() : "";
        long pubTs = asLong(map.get("pub_ts"));
        int frameCount = (int) asLong(map.get("frame_count"));
        double repSec = asDouble(map.get("rep_sec"));
        List<Interval> intervals = new ArrayList<>();
        Value ivList = map.get("intervals");
        if (ivList != null && ivList.hasListValue()) {
            for (Value item : ivList.getListValue().getValuesList()) {
                if (item.hasStructValue()) {
                    Map<String, Value> fields = item.getStructValue().getFieldsMap();
                    intervals.add(new Interval(asDouble(fields.get("start_sec")), asDouble(fields.get("end_sec"))));
                }
            }
        }
        return new VisualFramePayload(videoItemId, creatorId, platform, pubTs, frameCount, repSec, intervals);
    }

    private static long asLong(Value v) {
        if (v == null) {
            return 0L;
        }
        return switch (v.getKindCase()) {
            case INTEGER_VALUE -> v.getIntegerValue();
            case DOUBLE_VALUE -> (long) v.getDoubleValue();
            default -> 0L;
        };
    }

    private static double asDouble(Value v) {
        if (v == null) {
            return 0.0;
        }
        return switch (v.getKindCase()) {
            case DOUBLE_VALUE -> v.getDoubleValue();
            case INTEGER_VALUE -> (double) v.getIntegerValue();
            default -> 0.0;
        };
    }

    private static boolean isAlreadyExists(Throwable t) {
        Throwable cur = t;
        while (cur != null) {
            if (cur instanceof StatusRuntimeException sre
                    && sre.getStatus().getCode() == Status.Code.ALREADY_EXISTS) {
                return true;
            }
            cur = cur.getCause();
        }
        return false;
    }

    private static boolean isNotFound(Throwable t) {
        Throwable cur = t;
        while (cur != null) {
            if (cur instanceof StatusRuntimeException sre && sre.getStatus().getCode() == Status.Code.NOT_FOUND) {
                return true;
            }
            cur = cur.getCause();
        }
        return false;
    }

    private static String rootMessage(Throwable t) {
        if (t instanceof ExecutionException ee && ee.getCause() != null) {
            return ee.getCause().getMessage();
        }
        return t.getMessage();
    }
}

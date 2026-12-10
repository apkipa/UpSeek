package com.upseek.search;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.system.config.AiProviderService;
import com.upseek.system.config.AiProviderService.ResolvedModel;
import java.awt.Graphics2D;
import java.awt.RenderingHints;
import java.awt.image.BufferedImage;
import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.time.Duration;
import java.util.Base64;
import java.util.HexFormat;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.Semaphore;
import javax.imageio.IIOImage;
import javax.imageio.ImageIO;
import javax.imageio.ImageReader;
import javax.imageio.ImageWriteParam;
import javax.imageio.ImageWriter;
import javax.imageio.stream.ImageInputStream;
import javax.imageio.stream.MemoryCacheImageOutputStream;
import org.springframework.stereotype.Service;

/**
 * Query-side multimodal embedding client & image preprocessor matching Go's
 * {@code internal/infer/embed.go} and {@code internal/search/queryimage.go}.
 */
@Service
public class VisualEmbedClient {

    private static final int MAX_QUERY_IMAGE_SIDE = 640;
    private static final int MAX_QUERY_DECODE_SIDE = 12000;
    private static final long MAX_QUERY_TOTAL_PIXELS = 48_000_000L;
    private static final int MAX_QUERY_IMAGE_BYTES = 20 * 1024 * 1024;
    private static final int MAX_QUERY_B64_CHARS = 28 * 1024 * 1024;
    private static final int MAX_EMBED_RESPONSE_BYTES = 64 * 1024 * 1024;
    private static final Duration EMBED_TIMEOUT = Duration.ofMinutes(2);
    private static final HexFormat HEX = HexFormat.of();

    private final ObjectMapper mapper;
    private final HttpClient httpClient;
    private final Semaphore outboundSlots = new Semaphore(5);

    public VisualEmbedClient(ObjectMapper mapper) {
        this.mapper = mapper;
        this.httpClient = HttpClient.newBuilder()
                .connectTimeout(Duration.ofSeconds(10))
                .build();
    }

    public byte[] decodeQueryImage(String value) {
        if (value == null || value.isBlank()) {
            throw new BadQueryImageException("empty query image");
        }
        String raw = value.trim();
        if (raw.startsWith("data:")) {
            int comma = raw.indexOf(',');
            if (comma < 0 || !raw.substring(0, comma).contains("base64")) {
                throw new BadQueryImageException("invalid data URI");
            }
            raw = raw.substring(comma + 1).trim();
        }
        if (raw.isEmpty()) {
            throw new BadQueryImageException("empty base64 payload");
        }
        if (raw.length() > MAX_QUERY_B64_CHARS) {
            throw new BadQueryImageException("query image too large");
        }
        Base64.Decoder[] decoders = {
            Base64.getDecoder(),
            Base64.getUrlDecoder(),
            Base64.getMimeDecoder()
        };
        for (Base64.Decoder dec : decoders) {
            try {
                byte[] bytes = dec.decode(raw);
                if (bytes.length > MAX_QUERY_IMAGE_BYTES) {
                    throw new BadQueryImageException("query image exceeds 20 MiB limit");
                }
                if (bytes.length > 0) {
                    return bytes;
                }
            } catch (IllegalArgumentException ignored) {
                // try next alphabet
            }
        }
        throw new BadQueryImageException("invalid base64 image");
    }

    public String prepareQueryImage(byte[] raw) {
        try {
            int w;
            int h;
            try (ImageInputStream iis = ImageIO.createImageInputStream(new ByteArrayInputStream(raw))) {
                if (iis == null) {
                    throw new BadQueryImageException("unrecognized image");
                }
                Iterator<ImageReader> readers = ImageIO.getImageReaders(iis);
                if (!readers.hasNext()) {
                    throw new BadQueryImageException("unsupported image format");
                }
                ImageReader reader = readers.next();
                try {
                    reader.setInput(iis, true, true);
                    w = reader.getWidth(0);
                    h = reader.getHeight(0);
                } finally {
                    reader.dispose();
                }
            }
            if (w <= 0
                    || h <= 0
                    || w > MAX_QUERY_DECODE_SIDE
                    || h > MAX_QUERY_DECODE_SIDE
                    || (long) w * h > MAX_QUERY_TOTAL_PIXELS) {
                throw new BadQueryImageException("image dimensions out of bounds");
            }

            BufferedImage src = ImageIO.read(new ByteArrayInputStream(raw));
            if (src == null) {
                throw new BadQueryImageException("cannot decode image");
            }
            int sw = src.getWidth();
            int sh = src.getHeight();
            int dw = sw;
            int dh = sh;
            if (sw > MAX_QUERY_IMAGE_SIDE || sh > MAX_QUERY_IMAGE_SIDE) {
                double scale = (double) MAX_QUERY_IMAGE_SIDE / Math.max(sw, sh);
                dw = Math.max(1, (int) Math.round(sw * scale));
                dh = Math.max(1, (int) Math.round(sh * scale));
            }
            BufferedImage rgb = new BufferedImage(dw, dh, BufferedImage.TYPE_INT_RGB);
            Graphics2D g = rgb.createGraphics();
            try {
                g.setRenderingHint(RenderingHints.KEY_INTERPOLATION, RenderingHints.VALUE_INTERPOLATION_BICUBIC);
                g.setRenderingHint(RenderingHints.KEY_RENDERING, RenderingHints.VALUE_RENDER_QUALITY);
                g.drawImage(src, 0, 0, dw, dh, null);
            } finally {
                g.dispose();
            }

            ByteArrayOutputStream baos = new ByteArrayOutputStream();
            Iterator<ImageWriter> writers = ImageIO.getImageWritersByFormatName("jpg");
            if (!writers.hasNext()) {
                throw new IllegalStateException("no JPEG ImageWriter available");
            }
            ImageWriter writer = writers.next();
            try (MemoryCacheImageOutputStream mos = new MemoryCacheImageOutputStream(baos)) {
                writer.setOutput(mos);
                ImageWriteParam param = writer.getDefaultWriteParam();
                if (param.canWriteCompressed()) {
                    param.setCompressionMode(ImageWriteParam.MODE_EXPLICIT);
                    param.setCompressionQuality(0.90f);
                }
                writer.write(null, new IIOImage(rgb, null, null), param);
            } finally {
                writer.dispose();
            }
            return "data:image/jpeg;base64," + Base64.getEncoder().encodeToString(baos.toByteArray());
        } catch (BadQueryImageException e) {
            throw e;
        } catch (Exception e) {
            throw new BadQueryImageException("failed to process query image", e);
        }
    }

    public static String queryDigest(byte[] imageBytes, String text) {
        try {
            MessageDigest md = MessageDigest.getInstance("SHA-256");
            if (imageBytes != null && imageBytes.length > 0) {
                md.update(imageBytes);
            }
            if (text != null && !text.isEmpty()) {
                md.update(text.getBytes(StandardCharsets.UTF_8));
            }
            return HEX.formatHex(md.digest());
        } catch (Exception e) {
            throw new IllegalStateException(e);
        }
    }

    public float[] embedText(ResolvedModel model, String text) {
        return callSingle(model, text, true);
    }

    public float[] embedImage(ResolvedModel model, String imageDataUri, String instruction) {
        Map<String, String> item = new LinkedHashMap<>();
        item.put("image", imageDataUri);
        if (instruction != null && !instruction.isEmpty()) {
            item.put("text", instruction);
        }
        return callSingle(model, List.of(item), true);
    }

    private float[] callSingle(ResolvedModel model, Object input, boolean queryMode) {
        String driver = model.driver();
        String format = AiProviderService.DRIVER_BAILIAN.equals(driver) ? "float" : "base64";
        Boolean fusion = AiProviderService.DRIVER_BAILIAN.equals(driver) ? queryMode : null;
        try {
            return doCall(model, input, fusion, format);
        } catch (HttpStatusException e) {
            if (AiProviderService.DRIVER_OPENAI_COMPAT.equals(driver)
                    && "base64".equals(format)
                    && (e.status == 400 || e.status == 422)) {
                return doCall(model, input, fusion, "float");
            }
            throw e;
        }
    }

    private float[] doCall(ResolvedModel model, Object input, Boolean fusion, String format) {
        String base = AiProviderService.openAiBaseUrl(model.endpoint());
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("model", model.model());
        body.put("input", input);
        body.put("dimensions", model.dim());
        body.put("encoding_format", format);
        if (fusion != null) {
            body.put("enable_fusion", fusion);
        }

        try {
            outboundSlots.acquire();
            try {
                String jsonBody = mapper.writeValueAsString(body);
                HttpRequest.Builder req = HttpRequest.newBuilder(URI.create(base + "/embeddings"))
                        .timeout(EMBED_TIMEOUT)
                        .header("Content-Type", "application/json")
                        .POST(HttpRequest.BodyPublishers.ofString(jsonBody, StandardCharsets.UTF_8));
                if (model.credential() != null && !model.credential().isEmpty()) {
                    req.header("Authorization", "Bearer " + model.credential());
                }
                HttpResponse<InputStream> resp = httpClient.send(req.build(), HttpResponse.BodyHandlers.ofInputStream());
                byte[] rawResp;
                try (InputStream in = resp.body()) {
                    rawResp = in.readNBytes(MAX_EMBED_RESPONSE_BYTES + 1);
                }
                if (rawResp.length > MAX_EMBED_RESPONSE_BYTES) {
                    throw new IllegalStateException("embeddings response exceeds 64 MiB limit");
                }
                String respText = new String(rawResp, StandardCharsets.UTF_8);
                if (resp.statusCode() != 200) {
                    String preview = respText.substring(0, Math.min(respText.length(), 300));
                    throw new HttpStatusException(resp.statusCode(), "embeddings: " + resp.statusCode() + " " + preview);
                }
                JsonNode root = mapper.readTree(respText);
                JsonNode data = root.path("data");
                if (!data.isArray() || data.size() != 1) {
                    throw new IllegalStateException("embeddings: expected 1 item, got " + data.size());
                }
                JsonNode entry = data.get(0);
                if (entry.path("index").asInt(0) != 0) {
                    throw new IllegalStateException("embeddings: unexpected index " + entry.path("index").asInt());
                }
                float[] vec = decodeEmbeddingField(entry.get("embedding"));
                if (model.dim() > 0 && vec.length != model.dim()) {
                    throw new IllegalStateException(
                            "embeddings: dim " + vec.length + " != expected " + model.dim());
                }
                return vec;
            } finally {
                outboundSlots.release();
            }
        } catch (HttpStatusException e) {
            throw e;
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new IllegalStateException("embeddings interrupted", e);
        } catch (Exception e) {
            throw new IllegalStateException("embeddings call failed: " + e.getMessage(), e);
        }
    }

    static float[] decodeEmbeddingField(JsonNode node) {
        if (node == null || node.isNull()) {
            throw new IllegalStateException("empty embedding field");
        }
        if (node.isTextual()) {
            byte[] buf = Base64.getDecoder().decode(node.asText());
            if (buf.length == 0 || (buf.length % 4) != 0) {
                throw new IllegalStateException("invalid base64 embedding byte length " + buf.length);
            }
            ByteBuffer bb = ByteBuffer.wrap(buf).order(ByteOrder.LITTLE_ENDIAN);
            float[] vec = new float[buf.length / 4];
            for (int i = 0; i < vec.length; i++) {
                float v = bb.getFloat();
                if (!Float.isFinite(v)) {
                    throw new IllegalStateException("non-finite float32 at index " + i);
                }
                vec[i] = v;
            }
            return vec;
        }
        if (node.isArray() && !node.isEmpty()) {
            float[] vec = new float[node.size()];
            for (int i = 0; i < vec.length; i++) {
                JsonNode el = node.get(i);
                if (el == null || !el.isNumber()) {
                    throw new IllegalStateException("non-numeric embedding element at index " + i);
                }
                float v = (float) el.asDouble();
                if (!Float.isFinite(v)) {
                    throw new IllegalStateException("non-finite float32 at index " + i);
                }
                vec[i] = v;
            }
            return vec;
        }
        throw new IllegalStateException("empty embedding vector");
    }

    private static final class HttpStatusException extends RuntimeException {
        final int status;

        HttpStatusException(int status, String message) {
            super(message);
            this.status = status;
        }
    }
}

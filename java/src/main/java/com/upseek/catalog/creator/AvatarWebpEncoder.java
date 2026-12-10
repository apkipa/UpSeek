package com.upseek.catalog.creator;

import com.upseek.core.UrlRules;
import java.awt.Graphics2D;
import java.awt.RenderingHints;
import java.awt.image.BufferedImage;
import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.net.InetAddress;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.util.Iterator;
import javax.imageio.IIOImage;
import javax.imageio.ImageIO;
import javax.imageio.ImageReader;
import javax.imageio.ImageWriteParam;
import javax.imageio.ImageWriter;
import javax.imageio.stream.ImageInputStream;
import javax.imageio.stream.MemoryCacheImageOutputStream;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.stereotype.Component;

/**
 * SSRF-guarded creator avatar fetcher and 256px WebP thumbnail encoder using
 * {@code webp-imageio:0.1.6}.
 */
@Component
public class AvatarWebpEncoder {

    private static final int MAX_AVATAR_BYTES = 4 * 1024 * 1024;
    private static final int MAX_SIDE = 256;
    private static final int MAX_DECODE_SIDE = 8192;
    private static final long MAX_DECODE_PIXELS = 32_000_000L;
    private static final int MAX_REDIRECTS = 3;
    private static final Duration TIMEOUT = Duration.ofSeconds(5);
    private static final Logger log = LoggerFactory.getLogger(AvatarWebpEncoder.class);

    private final HttpClient httpClient = HttpClient.newBuilder()
            .connectTimeout(TIMEOUT)
            .followRedirects(HttpClient.Redirect.NEVER)
            .build();

    public byte[] fetchAndEncode(String avatarUrl) {
        if (!UrlRules.isHttpUrl(avatarUrl)) {
            return null;
        }
        try {
            byte[] raw = fetchPublicBytes(avatarUrl);
            if (raw == null || raw.length == 0) {
                return null;
            }
            return encodeThumbnailWebp(raw);
        } catch (Exception e) {
            log.debug("fetch creator avatar skipped url={} err={}", avatarUrl, e.getMessage());
            return null;
        }
    }

    private byte[] fetchPublicBytes(String initialUrl) throws Exception {
        String current = initialUrl;
        for (int hops = 0; hops <= MAX_REDIRECTS; hops++) {
            URI uri = URI.create(current);
            if (!UrlRules.isHttpUrl(current) || !isPublicHost(uri.getHost())) {
                return null;
            }
            HttpRequest req = HttpRequest.newBuilder(uri).timeout(TIMEOUT).GET().build();
            HttpResponse<InputStream> resp = httpClient.send(req, HttpResponse.BodyHandlers.ofInputStream());
            int status = resp.statusCode();
            if (status >= 300 && status < 400) {
                try (InputStream ignored = resp.body()) {
                    String loc = resp.headers().firstValue("Location").orElse("");
                    if (loc.isBlank() || hops == MAX_REDIRECTS) {
                        return null;
                    }
                    current = uri.resolve(loc).toString();
                    continue;
                }
            }
            if (status != 200) {
                try (InputStream ignored = resp.body()) {
                    return null;
                }
            }
            try (InputStream in = resp.body()) {
                byte[] buf = in.readNBytes(MAX_AVATAR_BYTES + 1);
                return buf.length > MAX_AVATAR_BYTES ? null : buf;
            }
        }
        return null;
    }

    static boolean isPublicHost(String host) {
        if (host == null || host.isBlank()) {
            return false;
        }
        try {
            InetAddress[] addrs = InetAddress.getAllByName(host);
            if (addrs.length == 0) {
                return false;
            }
            for (InetAddress addr : addrs) {
                if (!isPublicAddress(addr)) {
                    return false;
                }
            }
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    static boolean isPublicAddress(InetAddress addr) {
        if (addr == null
                || addr.isAnyLocalAddress()
                || addr.isLoopbackAddress()
                || addr.isLinkLocalAddress()
                || addr.isSiteLocalAddress()
                || addr.isMulticastAddress()) {
            return false;
        }
        byte[] raw = addr.getAddress();
        if (raw.length == 4) {
            int b0 = Byte.toUnsignedInt(raw[0]);
            int b1 = Byte.toUnsignedInt(raw[1]);
            int b2 = Byte.toUnsignedInt(raw[2]);
            // Block 0.0.0.0/8, 100.64.0.0/10 (CGNAT), 192.0.0.0/24, 198.18.0.0/15, 240.0.0.0/4
            if (b0 == 0
                    || (b0 == 100 && b1 >= 64 && b1 <= 127)
                    || (b0 == 192 && b1 == 0 && b2 == 0)
                    || (b0 == 198 && (b1 == 18 || b1 == 19))
                    || b0 >= 240) {
                return false;
            }
        } else if (raw.length == 16) {
            int b0 = Byte.toUnsignedInt(raw[0]);
            int b1 = Byte.toUnsignedInt(raw[1]);
            int b2 = Byte.toUnsignedInt(raw[2]);
            int b3 = Byte.toUnsignedInt(raw[3]);
            // Block IPv6 ULA fc00::/7, link-local fe80::/10, documentation 2001:db8::/32
            if ((b0 & 0xFE) == 0xFC
                    || (b0 == 0xFE && (b1 & 0xC0) == 0x80)
                    || (b0 == 0x20 && b1 == 0x01 && b2 == 0x0D && b3 == 0xB8)) {
                return false;
            }
        }
        return true;
    }

    public byte[] encodeThumbnailWebp(byte[] raw) {
        if (raw == null || raw.length == 0 || raw.length > MAX_AVATAR_BYTES) {
            return null;
        }
        try {
            int probeW;
            int probeH;
            try (ImageInputStream iis = ImageIO.createImageInputStream(new ByteArrayInputStream(raw))) {
                if (iis == null) {
                    return null;
                }
                Iterator<ImageReader> readers = ImageIO.getImageReaders(iis);
                if (!readers.hasNext()) {
                    return null;
                }
                ImageReader reader = readers.next();
                try {
                    reader.setInput(iis, true, true);
                    probeW = reader.getWidth(0);
                    probeH = reader.getHeight(0);
                } finally {
                    reader.dispose();
                }
            }
            if (probeW <= 0
                    || probeH <= 0
                    || probeW > MAX_DECODE_SIDE
                    || probeH > MAX_DECODE_SIDE
                    || (long) probeW * probeH > MAX_DECODE_PIXELS) {
                return null;
            }

            BufferedImage src = ImageIO.read(new ByteArrayInputStream(raw));
            if (src == null || src.getWidth() <= 0 || src.getHeight() <= 0) {
                return null;
            }
            int sw = src.getWidth();
            int sh = src.getHeight();
            int dw = sw;
            int dh = sh;
            if (sw > MAX_SIDE || sh > MAX_SIDE) {
                double scale = (double) MAX_SIDE / Math.max(sw, sh);
                dw = Math.max(1, (int) Math.round(sw * scale));
                dh = Math.max(1, (int) Math.round(sh * scale));
            }
            BufferedImage scaled = new BufferedImage(dw, dh, BufferedImage.TYPE_INT_ARGB);
            Graphics2D g = scaled.createGraphics();
            try {
                g.setRenderingHint(RenderingHints.KEY_INTERPOLATION, RenderingHints.VALUE_INTERPOLATION_BICUBIC);
                g.setRenderingHint(RenderingHints.KEY_RENDERING, RenderingHints.VALUE_RENDER_QUALITY);
                g.drawImage(src, 0, 0, dw, dh, null);
            } finally {
                g.dispose();
            }

            Iterator<ImageWriter> writers = ImageIO.getImageWritersByMIMEType("image/webp");
            if (!writers.hasNext()) {
                return null;
            }
            ImageWriter writer = writers.next();
            ByteArrayOutputStream baos = new ByteArrayOutputStream();
            try (MemoryCacheImageOutputStream mos = new MemoryCacheImageOutputStream(baos)) {
                writer.setOutput(mos);
                ImageWriteParam param = writer.getDefaultWriteParam();
                if (param.canWriteCompressed()) {
                    param.setCompressionMode(ImageWriteParam.MODE_EXPLICIT);
                    String[] types = param.getCompressionTypes();
                    if (types != null && types.length > 0) {
                        param.setCompressionType(types[0]);
                    }
                    param.setCompressionQuality(0.80f);
                }
                writer.write(null, new IIOImage(scaled, null, null), param);
            } finally {
                writer.dispose();
            }
            return baos.toByteArray();
        } catch (Exception e) {
            log.debug("encodeThumbnailWebp failed: {}", e.getMessage());
            return null;
        }
    }
}

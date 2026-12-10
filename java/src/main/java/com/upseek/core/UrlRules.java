package com.upseek.core;

import java.net.URI;
import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Pure offline string URL parsing, BV/av bijection, search token extraction,
 * and exact-second jump URL rendering (zero network I/O; mirrors
 * golang/internal/extractor offline rules).
 */
public final class UrlRules {

    private UrlRules() {}

    private static final Pattern BV_ID_RE = Pattern.compile("^BV[0-9A-Za-z]{10}$");
    private static final Pattern BV_PATTERN = Pattern.compile("(BV[0-9A-Za-z]{10})");
    private static final Pattern AV_PATTERN = Pattern.compile("(?i)(?:^|/)av([1-9][0-9]{0,18})(?:$|/)");
    private static final Pattern YT_VIDEO_ID_RE = Pattern.compile("^[A-Za-z0-9_-]{11}$");
    private static final Pattern YT_CHANNEL_PATH_RE =
            Pattern.compile("^/(?:@[^/]+|(?:channel|c|user)/[^/]+)(?:/(?:videos|shorts|streams|featured))?/?$");

    private static final long BILI_XOR_CODE = 23442827791579L;
    private static final long BILI_MASK_CODE = 2251799813685247L;
    private static final long BILI_MAX_AID = 1L << 51;
    private static final String BILI_ALPHABET =
            "FcwAPNKTMug3GV5Lj7EJnHpWsx4tb8haYeviqBz6rkCy12mUSDQX9RdoZf";
    private static final byte[] BILI_ALPHABET_REV = new byte[128];

    static {
        java.util.Arrays.fill(BILI_ALPHABET_REV, (byte) -1);
        for (int i = 0; i < BILI_ALPHABET.length(); i++) {
            BILI_ALPHABET_REV[BILI_ALPHABET.charAt(i)] = (byte) i;
        }
    }

    public record ParsedIds(
            String platform,
            String externalId,
            String partId,
            int pageNo,
            String canonicalUrl,
            String rawUrl) {
        public String offlineSourceKey() {
            return externalId == null ? "" : externalId.trim();
        }
    }

    public static boolean isHttpUrl(String raw) {
        if (raw == null || raw.isBlank()) {
            return false;
        }
        try {
            URI u = URI.create(raw.trim());
            String scheme = u.getScheme();
            return ("http".equalsIgnoreCase(scheme) || "https".equalsIgnoreCase(scheme))
                    && u.getHost() != null
                    && !u.getHost().isBlank();
        } catch (IllegalArgumentException e) {
            return false;
        }
    }

    public static long bvToAv(String bvid) {
        if (bvid == null || bvid.length() != 12 || !bvid.startsWith("BV1")) {
            return -1;
        }
        char[] b = bvid.toCharArray();
        char t = b[3];
        b[3] = b[9];
        b[9] = t;
        t = b[4];
        b[4] = b[7];
        b[7] = t;
        long tmp = 0;
        for (int i = 3; i < 12; i++) {
            char c = b[i];
            if (c >= 128 || BILI_ALPHABET_REV[c] < 0) {
                return -1;
            }
            tmp = tmp * 58L + BILI_ALPHABET_REV[c];
        }
        long aid = (tmp & BILI_MASK_CODE) ^ BILI_XOR_CODE;
        return (aid > 0 && aid < BILI_MAX_AID) ? aid : -1;
    }

    public static String avToBv(long aid) {
        if (aid <= 0 || aid >= BILI_MAX_AID) {
            return null;
        }
        char[] b = {'B', 'V', '1', '0', '0', '0', '0', '0', '0', '0', '0', '0'};
        int idx = 11;
        long tmp = (BILI_MAX_AID | aid) ^ BILI_XOR_CODE;
        while (tmp > 0 && idx >= 3) {
            b[idx] = BILI_ALPHABET.charAt((int) (tmp % 58L));
            tmp /= 58L;
            idx--;
        }
        if (tmp != 0) {
            return null;
        }
        char t = b[3];
        b[3] = b[9];
        b[9] = t;
        t = b[4];
        b[4] = b[7];
        b[7] = t;
        return new String(b);
    }

    public static String detectPlatform(String rawUrl) {
        URI u = parseHttpUri(rawUrl);
        if (u == null) {
            return "other";
        }
        String host = u.getHost().toLowerCase(Locale.ROOT);
        if (host.equals("bilibili.com") || host.endsWith(".bilibili.com")) {
            return "bilibili";
        }
        return switch (host) {
            case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com", "youtu.be", "www.youtu.be" ->
                "youtube";
            default -> "other";
        };
    }

    public static boolean isYouTubeChannelUrl(String rawUrl) {
        URI u = parseHttpUri(rawUrl);
        if (u == null || !"youtube".equals(detectPlatform(rawUrl))) {
            return false;
        }
        String host = u.getHost().toLowerCase(Locale.ROOT);
        if (host.equals("youtu.be") || host.equals("www.youtu.be")) {
            return false;
        }
        String path = u.getRawPath();
        return path != null && YT_CHANNEL_PATH_RE.matcher(path).matches();
    }

    public static ParsedIds analyze(String rawUrl) {
        String platform = detectPlatform(rawUrl);
        return switch (platform) {
            case "bilibili" -> analyzeBilibili(rawUrl);
            case "youtube" -> analyzeYouTube(rawUrl);
            default -> null;
        };
    }

    public static List<String> searchTokens(String rawUrl) {
        ParsedIds ids = analyze(rawUrl);
        if (ids == null || ids.externalId() == null || ids.externalId().isEmpty()) {
            return List.of();
        }
        if ("bilibili".equals(ids.platform())) {
            List<String> out = new ArrayList<>(3);
            if (ids.pageNo() > 1) {
                out.add(ids.externalId() + "?p=" + ids.pageNo());
            }
            out.add(ids.externalId());
            long aid = bvToAv(ids.externalId());
            if (aid > 0) {
                out.add("av" + aid);
            }
            return out;
        }
        if ("youtube".equals(ids.platform())) {
            return List.of(ids.externalId());
        }
        return List.of();
    }

    public static String renderJumpUrl(String platform, String sourceUrl, int sec) {
        int clamped = Math.max(sec, 0);
        String trimmed = sourceUrl == null ? "" : sourceUrl.trim();
        String effPlatform = (platform != null && !platform.isBlank() && !"other".equals(platform))
                ? platform
                : detectPlatform(trimmed);
        if ("bilibili".equals(effPlatform)) {
            ParsedIds ids = analyzeBilibili(trimmed);
            if (ids != null && BV_ID_RE.matcher(ids.externalId()).matches()) {
                return "https://www.bilibili.com/video/" + ids.externalId()
                        + "?p=" + Math.max(ids.pageNo(), 1)
                        + "&t=" + clamped;
            }
        } else if ("youtube".equals(effPlatform)) {
            ParsedIds ids = analyzeYouTube(trimmed);
            if (ids != null && YT_VIDEO_ID_RE.matcher(ids.externalId()).matches()) {
                return "https://www.youtube.com/watch?v=" + ids.externalId() + "&t=" + clamped + "s";
            }
        }
        return isHttpUrl(trimmed) ? trimmed : "";
    }

    public static String sourceKey(String externalId, String partId) {
        String ext = externalId == null ? "" : externalId.trim();
        String part = partId == null ? "" : partId.trim();
        if (ext.isEmpty()) {
            return "";
        }
        if (!part.isEmpty() && !part.equals(ext)) {
            return ext + ":" + part;
        }
        return ext;
    }

    public static List<String> normalizeTags(List<String> raw) {
        if (raw == null || raw.isEmpty()) {
            return List.of();
        }
        List<String> out = new ArrayList<>(raw.size());
        java.util.Set<String> seen = new java.util.HashSet<>();
        for (String t : raw) {
            if (t == null) {
                continue;
            }
            String s = t.trim();
            if (s.isEmpty()) {
                continue;
            }
            if (seen.add(s.toLowerCase(Locale.ROOT))) {
                out.add(s);
            }
        }
        return out;
    }

    private static ParsedIds analyzeBilibili(String rawUrl) {
        URI u = parseHttpUri(rawUrl);
        if (u == null) {
            return null;
        }
        String host = u.getHost().toLowerCase(Locale.ROOT);
        if (!host.equals("bilibili.com") && !host.endsWith(".bilibili.com")) {
            return null;
        }
        String path = u.getRawPath() == null ? "" : u.getRawPath();
        String bvid = null;
        Matcher bvM = BV_PATTERN.matcher(path);
        if (bvM.find() && BV_ID_RE.matcher(bvM.group(1)).matches()) {
            bvid = bvM.group(1);
        } else {
            Matcher avM = AV_PATTERN.matcher(path);
            if (avM.find()) {
                try {
                    long aid = Long.parseLong(avM.group(1));
                    bvid = avToBv(aid);
                } catch (NumberFormatException ignored) {
                    return null;
                }
            }
        }
        if (bvid == null || bvid.isEmpty()) {
            return null;
        }
        int pageNo = 1;
        String p = parseQueryParams(u.getRawQuery()).get("p");
        if (p != null && !p.isEmpty()) {
            try {
                int parsed = Integer.parseInt(p);
                if (parsed > 0) {
                    pageNo = parsed;
                }
            } catch (NumberFormatException ignored) {
                // default to page 1
            }
        }
        String canonical = "https://www.bilibili.com/video/" + bvid + (pageNo > 1 ? "?p=" + pageNo : "");
        return new ParsedIds("bilibili", bvid, "", pageNo, canonical, rawUrl.trim());
    }

    private static ParsedIds analyzeYouTube(String rawUrl) {
        URI u = parseHttpUri(rawUrl);
        if (u == null) {
            return null;
        }
        String host = u.getHost().toLowerCase(Locale.ROOT);
        String id = null;
        String path = u.getRawPath() == null ? "" : u.getRawPath();
        if (host.equals("youtu.be") || host.equals("www.youtu.be")) {
            String seg = path.startsWith("/") ? path.substring(1) : path;
            int slash = seg.indexOf('/');
            if (slash >= 0) {
                seg = seg.substring(0, slash);
            }
            if (YT_VIDEO_ID_RE.matcher(seg).matches()) {
                id = seg;
            }
        } else {
            String v = parseQueryParams(u.getRawQuery()).get("v");
            if (v != null && YT_VIDEO_ID_RE.matcher(v).matches()) {
                id = v;
            } else {
                for (String prefix : List.of("/shorts/", "/embed/", "/live/", "/v/")) {
                    if (path.startsWith(prefix)) {
                        String seg = path.substring(prefix.length());
                        int slash = seg.indexOf('/');
                        if (slash >= 0) {
                            seg = seg.substring(0, slash);
                        }
                        if (YT_VIDEO_ID_RE.matcher(seg).matches()) {
                            id = seg;
                            break;
                        }
                    }
                }
            }
        }
        if (id == null) {
            return null;
        }
        return new ParsedIds("youtube", id, id, 1, "https://www.youtube.com/watch?v=" + id, rawUrl.trim());
    }

    private static URI parseHttpUri(String raw) {
        if (!isHttpUrl(raw)) {
            return null;
        }
        return URI.create(raw.trim());
    }

    static Map<String, String> parseQueryParams(String rawQuery) {
        if (rawQuery == null || rawQuery.isEmpty()) {
            return Map.of();
        }
        Map<String, String> out = new LinkedHashMap<>();
        for (String pair : rawQuery.split("&")) {
            int eq = pair.indexOf('=');
            if (eq <= 0) {
                continue;
            }
            String k = safeDecode(pair.substring(0, eq));
            String v = safeDecode(pair.substring(eq + 1));
            out.putIfAbsent(k, v);
        }
        return out;
    }

    private static String safeDecode(String raw) {
        try {
            return URLDecoder.decode(raw, StandardCharsets.UTF_8);
        } catch (IllegalArgumentException e) {
            return raw;
        }
    }
}

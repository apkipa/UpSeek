package com.upseek.storage;

import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.security.SecureRandom;
import java.util.HexFormat;
import java.util.Locale;
import java.util.UUID;

/**
 * Immutable S3 object key layout & SHA-256 helpers matching golang/internal/blob/s3.go.
 */
public final class ObjectKeys {

    private ObjectKeys() {}

    public static final String CACHE_CONTROL_IMMUTABLE = "private, max-age=86400, immutable";

    private static final SecureRandom RNG = new SecureRandom();
    private static final HexFormat HEX = HexFormat.of();

    public static String newToken() {
        byte[] b = new byte[6];
        RNG.nextBytes(b);
        return HEX.formatHex(b);
    }

    public static String uploadKey(String ext) {
        String clean = sanitizeExt(ext, "mp4");
        return "uploads/" + UUID.randomUUID() + "." + clean;
    }

    public static String videoPrefix(long videoId) {
        return "videos/" + videoId + "/";
    }

    public static String videoAssetKey(long videoId, String kind, String token, String ext) {
        return "videos/" + videoId + "/" + kind + "_" + token + "." + sanitizeExt(ext, "bin");
    }

    public static String creatorAvatarKey(long creatorId, String token) {
        return "avatars/" + creatorId + "/avatar_" + token + ".webp";
    }

    public static String tmpGenPrefix(long taskId, long dispatchGen) {
        if (dispatchGen > 0) {
            return "tmp/" + taskId + "/" + dispatchGen + "/";
        }
        return "tmp/" + taskId + "/";
    }

    public static String tmpAttemptPrefix(long taskId, long dispatchGen, int attempt) {
        long g = Math.max(dispatchGen, 0L);
        int a = Math.max(attempt, 0);
        return "tmp/" + taskId + "/" + g + "/" + a + "/";
    }

    public static String tmpCancelKey(long taskId, long dispatchGen) {
        if (dispatchGen > 0) {
            return "tmp/cancel/" + taskId + "/" + dispatchGen;
        }
        return "tmp/cancel/" + taskId;
    }

    public static String normalizeSha256Hex(String raw) {
        if (raw == null) {
            return null;
        }
        String s = raw.trim().toLowerCase(Locale.ROOT);
        if (s.length() != 64) {
            return null;
        }
        for (int i = 0; i < 64; i++) {
            char c = s.charAt(i);
            if ((c < '0' || c > '9') && (c < 'a' || c > 'f')) {
                return null;
            }
        }
        return s;
    }

    public static byte[] decodeSha256Hex(String raw) {
        if (raw == null || raw.isEmpty()) {
            return null;
        }
        String norm = normalizeSha256Hex(raw);
        if (norm == null) {
            throw new IllegalArgumentException("invalid sha256 hex");
        }
        return HEX.parseHex(norm);
    }

    public static String encodeSha256Hex(byte[] digest) {
        if (digest == null || digest.length != 32) {
            return "";
        }
        return HEX.formatHex(digest);
    }

    public static String sha256Hex(byte[] data) {
        try {
            MessageDigest md = MessageDigest.getInstance("SHA-256");
            return HEX.formatHex(md.digest(data == null ? new byte[0] : data));
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    public static String extFromFilename(String filename, String fallback) {
        if (filename == null || filename.isBlank()) {
            return fallback;
        }
        int dot = filename.lastIndexOf('.');
        if (dot < 0 || dot == filename.length() - 1) {
            return fallback;
        }
        return sanitizeExt(filename.substring(dot + 1), fallback);
    }

    private static String sanitizeExt(String ext, String fallback) {
        if (ext == null) {
            return fallback;
        }
        StringBuilder sb = new StringBuilder();
        String s = ext.trim().toLowerCase(Locale.ROOT);
        if (s.startsWith(".")) {
            s = s.substring(1);
        }
        for (int i = 0; i < s.length() && sb.length() < 12; i++) {
            char c = s.charAt(i);
            if ((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
                sb.append(c);
            }
        }
        return sb.isEmpty() ? fallback : sb.toString();
    }
}

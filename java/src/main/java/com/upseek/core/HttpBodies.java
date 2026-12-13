package com.upseek.core;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import jakarta.servlet.http.HttpServletRequest;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.Iterator;
import java.util.Set;

/**
 * Shared bounded HTTP request body readers so controllers enforce payload size
 * limits and strict JSON validation consistently without duplicating stream I/O.
 */
public final class HttpBodies {

    private HttpBodies() {}

    public static byte[] readBytes(
            HttpServletRequest request, int maxBytes, int tooLargeStatus, String tooLargeError) {
        byte[] buf;
        try (InputStream in = request.getInputStream()) {
            buf = in.readNBytes(maxBytes + 1);
        } catch (IOException e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (buf.length > maxBytes) {
            throw new ApiException(tooLargeStatus, tooLargeError);
        }
        return buf;
    }

    public static byte[] readBytes(HttpServletRequest request, int maxBytes) {
        return readBytes(request, maxBytes, 400, ErrorCodes.INVALID_REQUEST);
    }

    public static String readNonEmptyUtf8(
            HttpServletRequest request, int maxBytes, int tooLargeStatus, String tooLargeError) {
        byte[] buf = readBytes(request, maxBytes, tooLargeStatus, tooLargeError);
        if (buf.length == 0) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        return new String(buf, StandardCharsets.UTF_8);
    }

    public static String readTrimmedUtf8(HttpServletRequest request, int maxBytes) {
        byte[] buf = readBytes(request, maxBytes);
        return new String(buf, StandardCharsets.UTF_8).trim();
    }

    public static <T> T readJson(
            HttpServletRequest request, int maxBytes, ObjectMapper mapper, Class<T> type) {
        byte[] buf = readBytes(request, maxBytes);
        if (buf.length == 0) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        try {
            T parsed = mapper.readValue(buf, type);
            if (parsed == null) {
                throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
            }
            return parsed;
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
    }

    public static JsonNode readStrictJsonObject(
            HttpServletRequest request,
            int maxBytes,
            ObjectMapper mapper,
            boolean allowEmpty,
            Set<String> allowedKeys) {
        String text = readTrimmedUtf8(request, maxBytes);
        if (text.isEmpty()) {
            if (allowEmpty) {
                return null;
            }
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        JsonNode root;
        try {
            root = mapper.readTree(text);
        } catch (Exception e) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (root == null || !root.isObject()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (allowedKeys != null) {
            Iterator<String> it = root.fieldNames();
            while (it.hasNext()) {
                if (!allowedKeys.contains(it.next())) {
                    throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
                }
            }
        }
        return root;
    }
}

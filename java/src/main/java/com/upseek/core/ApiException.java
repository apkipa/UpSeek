package com.upseek.core;

import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * Domain/HTTP exception mapped directly to the Go-compatible JSON envelope
 * {@code {"error": "<code>", ...extra}}.
 */
public class ApiException extends RuntimeException {

    private final int httpStatus;
    private final String errorCode;
    private final Map<String, Object> extra;

    public ApiException(int httpStatus, String errorCode) {
        this(httpStatus, errorCode, null, null);
    }

    public ApiException(int httpStatus, String errorCode, Throwable cause) {
        this(httpStatus, errorCode, null, cause);
    }

    public ApiException(int httpStatus, String errorCode, Map<String, Object> extra) {
        this(httpStatus, errorCode, extra, null);
    }

    public ApiException(int httpStatus, String errorCode, Map<String, Object> extra, Throwable cause) {
        super(errorCode, cause);
        this.httpStatus = httpStatus;
        this.errorCode = errorCode;
        this.extra = extra == null || extra.isEmpty()
                ? Collections.emptyMap()
                : Collections.unmodifiableMap(new LinkedHashMap<>(extra));
    }

    public int getHttpStatus() {
        return httpStatus;
    }

    public String getErrorCode() {
        return errorCode;
    }

    public Map<String, Object> getExtra() {
        return extra;
    }

    public Map<String, Object> toBody() {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("error", errorCode);
        body.putAll(extra);
        return body;
    }
}

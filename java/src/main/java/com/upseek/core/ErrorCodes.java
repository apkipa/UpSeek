package com.upseek.core;

/**
 * Canonical API error codes shared across controllers and frontend
 * (byte-for-byte compatible with frontend/src/errors.ts).
 */
public final class ErrorCodes {

    private ErrorCodes() {}

    public static final String UNAUTHORIZED = "unauthorized";
    public static final String FORBIDDEN = "forbidden";
    public static final String NOT_FOUND = "not_found";
    public static final String INVALID_REQUEST = "invalid_request";
    public static final String DB_ERROR = "db_error";
    public static final String STORAGE_ERROR = "storage_error";
    public static final String INTERNAL_ERROR = "internal_error";
    public static final String RATE_LIMITED = "rate_limited";
    public static final String ALREADY_EXISTS = "already_exists";
    public static final String INVALID_CREDENTIALS = "invalid_credentials";
    public static final String USER_DISABLED = "user_disabled";
    public static final String WEAK_PASSWORD = "weak_password";
    public static final String UPLOAD_SESSION_NOT_FOUND = "upload_session_not_found";
    public static final String UPLOAD_SESSION_LOST = "upload_session_lost";
    public static final String COMPLETE_IN_PROGRESS = "complete_in_progress";
    public static final String SHA256_MISMATCH = "sha256_mismatch";
}

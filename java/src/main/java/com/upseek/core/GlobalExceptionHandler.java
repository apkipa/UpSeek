package com.upseek.core;

import jakarta.servlet.http.HttpServletRequest;
import java.util.Map;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.http.converter.HttpMessageNotReadableException;
import org.springframework.security.access.AccessDeniedException;
import org.springframework.web.HttpRequestMethodNotSupportedException;
import org.springframework.web.bind.MethodArgumentNotValidException;
import org.springframework.web.bind.MissingServletRequestParameterException;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.RestControllerAdvice;
import org.springframework.web.context.request.async.AsyncRequestNotUsableException;
import org.springframework.web.context.request.async.AsyncRequestTimeoutException;
import org.springframework.web.method.annotation.MethodArgumentTypeMismatchException;
import org.springframework.web.servlet.resource.NoResourceFoundException;

@RestControllerAdvice
public class GlobalExceptionHandler {

    private static final Logger log = LoggerFactory.getLogger(GlobalExceptionHandler.class);

    @ExceptionHandler(ApiException.class)
    public ResponseEntity<Map<String, Object>> handleApi(ApiException ex, HttpServletRequest request) {
        if (request != null) {
            request.setAttribute(RequestIdFilter.ATTR_ERROR_CODE, ex.getErrorCode());
        }
        int status = ex.getHttpStatus();
        if (status >= 500) {
            String method = request != null ? request.getMethod() : "";
            String path = request != null ? request.getRequestURI() : "";
            Throwable cause = ex.getCause();
            if (status == 502 || status == 503 || status == 504) {
                if (cause != null) {
                    log.warn(
                            "api upstream error method={} path={} status={} code={} err={}",
                            method,
                            path,
                            status,
                            ex.getErrorCode(),
                            cause.getMessage(),
                            cause);
                } else {
                    log.warn(
                            "api upstream error method={} path={} status={} code={} extra={}",
                            method,
                            path,
                            status,
                            ex.getErrorCode(),
                            ex.getExtra());
                }
            } else {
                log.error(
                        "api internal error method={} path={} status={} code={}",
                        method,
                        path,
                        status,
                        ex.getErrorCode(),
                        cause != null ? cause : ex);
            }
        }
        return ResponseEntity.status(status).body(ex.toBody());
    }

    @ExceptionHandler({
        MethodArgumentNotValidException.class,
        HttpMessageNotReadableException.class,
        MethodArgumentTypeMismatchException.class,
        MissingServletRequestParameterException.class
    })
    public ResponseEntity<Map<String, Object>> handleBadRequest(Exception ex) {
        return ResponseEntity.badRequest().body(Map.of("error", ErrorCodes.INVALID_REQUEST));
    }

    @ExceptionHandler(NoResourceFoundException.class)
    public ResponseEntity<Map<String, Object>> handleNotFound(NoResourceFoundException ex) {
        return ResponseEntity.status(HttpStatus.NOT_FOUND).body(Map.of("error", ErrorCodes.NOT_FOUND));
    }

    @ExceptionHandler(HttpRequestMethodNotSupportedException.class)
    public ResponseEntity<Map<String, Object>> handleMethodNotAllowed(HttpRequestMethodNotSupportedException ex) {
        return ResponseEntity.status(HttpStatus.METHOD_NOT_ALLOWED)
                .body(Map.of("error", "method_not_allowed"));
    }

    @ExceptionHandler(AccessDeniedException.class)
    public ResponseEntity<Map<String, Object>> handleAccessDenied(AccessDeniedException ex) {
        return ResponseEntity.status(HttpStatus.FORBIDDEN).body(Map.of("error", ErrorCodes.FORBIDDEN));
    }

    @ExceptionHandler({AsyncRequestTimeoutException.class, AsyncRequestNotUsableException.class})
    public void handleAsyncDisconnect(Exception ex) {
        // Normal SSE timeout or client disconnect; response stream is already closed/text/event-stream
    }

    @ExceptionHandler(Exception.class)
    public ResponseEntity<Map<String, Object>> handleUnexpected(Exception ex) {
        log.error("unhandled http exception", ex);
        return ResponseEntity.status(HttpStatus.INTERNAL_SERVER_ERROR)
                .body(Map.of("error", ErrorCodes.INTERNAL_ERROR));
    }
}

package com.upseek.core;

import jakarta.servlet.FilterChain;
import jakarta.servlet.ServletException;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.security.SecureRandom;
import java.util.HexFormat;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.slf4j.MDC;
import org.springframework.core.Ordered;
import org.springframework.core.annotation.Order;
import org.springframework.stereotype.Component;
import org.springframework.web.filter.OncePerRequestFilter;

/**
 * Attaches a 16-hex-char request_id to MDC & response header X-Request-Id and
 * logs structured request completion metrics matching Go's httpapi middleware.
 */
@Component
@Order(Ordered.HIGHEST_PRECEDENCE)
public class RequestIdFilter extends OncePerRequestFilter {

    public static final String ATTR_USER_ID = "upseek.user_id";
    public static final String ATTR_ERROR_CODE = "upseek.error_code";

    private static final Logger log = LoggerFactory.getLogger(RequestIdFilter.class);
    private static final SecureRandom RNG = new SecureRandom();
    private static final HexFormat HEX = HexFormat.of();

    @Override
    protected void doFilterInternal(HttpServletRequest req, HttpServletResponse resp, FilterChain chain)
            throws ServletException, IOException {
        byte[] buf = new byte[8];
        RNG.nextBytes(buf);
        String reqId = HEX.formatHex(buf);
        long startNs = System.nanoTime();
        MDC.put("request_id", reqId);
        resp.setHeader("X-Request-Id", reqId);
        try {
            chain.doFilter(req, resp);
        } finally {
            long durMs = (System.nanoTime() - startNs) / 1_000_000L;
            Object uid = req.getAttribute(ATTR_USER_ID);
            Object errCode = req.getAttribute(ATTR_ERROR_CODE);
            if (uid != null && errCode != null) {
                log.info(
                        "http request request_id={} user_id={} method={} path={} status={} error={} dur_ms={}",
                        reqId,
                        uid,
                        req.getMethod(),
                        req.getRequestURI(),
                        resp.getStatus(),
                        errCode,
                        durMs);
            } else if (uid != null) {
                log.info(
                        "http request request_id={} user_id={} method={} path={} status={} dur_ms={}",
                        reqId,
                        uid,
                        req.getMethod(),
                        req.getRequestURI(),
                        resp.getStatus(),
                        durMs);
            } else if (errCode != null) {
                log.info(
                        "http request request_id={} method={} path={} status={} error={} dur_ms={}",
                        reqId,
                        req.getMethod(),
                        req.getRequestURI(),
                        resp.getStatus(),
                        errCode,
                        durMs);
            } else {
                log.info(
                        "http request request_id={} method={} path={} status={} dur_ms={}",
                        reqId,
                        req.getMethod(),
                        req.getRequestURI(),
                        resp.getStatus(),
                        durMs);
            }
            MDC.remove("request_id");
        }
    }
}

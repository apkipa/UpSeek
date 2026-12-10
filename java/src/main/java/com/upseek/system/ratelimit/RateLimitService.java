package com.upseek.system.ratelimit;

import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.core.UpseekProperties;
import com.upseek.system.auth.SessionPrincipal;
import com.upseek.system.config.SysConfigService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.net.InetAddress;
import java.util.List;
import java.util.Map;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.core.script.DefaultRedisScript;
import org.springframework.stereotype.Service;

/**
 * Fixed-window Redis Lua rate limiter per (scope, identity), fail-open on Redis errors,
 * reading live overrides from {@link SysConfigService} ({@code ratelimit.<scope>}).
 */
@Service
public class RateLimitService {

    public record Rule(int limit, int windowSec) {}

    public record Decision(boolean allowed, Rule rule) {}

    public static final Map<String, Rule> DEFAULTS = Map.of(
            "login", new Rule(20, 60),
            "search", new Rule(60, 60),
            "ingest", new Rule(10, 60),
            "summary", new Rule(5, 60));

    private static final Rule FALLBACK_RULE = new Rule(60, 60);
    private static final Logger log = LoggerFactory.getLogger(RateLimitService.class);
    private static final DefaultRedisScript<Long> INCR_EXPIRE_SCRIPT = new DefaultRedisScript<>(
            "local v = redis.call('INCR', KEYS[1])\n"
                    + "if v == 1 or redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], ARGV[1]) end\n"
                    + "return v",
            Long.class);

    private final StringRedisTemplate coreRedis;
    private final SysConfigService sysConfig;
    private final List<String> trustedProxies;

    public RateLimitService(
            @Qualifier("coreRedisTemplate") StringRedisTemplate coreRedis,
            SysConfigService sysConfig,
            UpseekProperties props) {
        this.coreRedis = coreRedis;
        this.sysConfig = sysConfig;
        this.trustedProxies = props.getHttp().getTrustedProxies();
    }

    public Rule rule(String scope) {
        Rule base = DEFAULTS.getOrDefault(scope, FALLBACK_RULE);
        String key = "ratelimit." + scope;
        int limit = sysConfig.getInt(key, "limit", base.limit());
        int windowSec = sysConfig.getInt(key, "window_sec", base.windowSec());
        if (windowSec <= 0) {
            windowSec = 60;
        }
        return new Rule(limit, windowSec);
    }

    public Decision allow(String scope, String identity) {
        Rule rule = rule(scope);
        if (rule.limit() <= 0) {
            return new Decision(true, rule);
        }
        String key = "upseek:ratelimit:" + scope + ":" + identity;
        try {
            Long count = coreRedis.execute(
                    INCR_EXPIRE_SCRIPT, List.of(key), String.valueOf(rule.windowSec()));
            if (count == null) {
                return new Decision(true, rule);
            }
            return new Decision(count <= rule.limit(), rule);
        } catch (Exception e) {
            log.warn("ratelimit redis error (fail-open) scope={} err={}", scope, e.getMessage());
            return new Decision(true, rule);
        }
    }

    public void enforce(String scope, HttpServletRequest request, HttpServletResponse response) {
        String identity;
        if ("login".equals(scope)) {
            identity = resolveClientIp(request);
        } else {
            SessionPrincipal principal = SessionPrincipal.current();
            identity = (principal != null && principal.userId() > 0)
                    ? String.valueOf(principal.userId())
                    : resolveClientIp(request);
        }
        Decision decision = allow(scope, identity);
        if (!decision.allowed()) {
            if (response != null) {
                response.setHeader("Retry-After", String.valueOf(decision.rule().windowSec()));
            }
            throw new ApiException(429, ErrorCodes.RATE_LIMITED);
        }
    }

    String resolveClientIp(HttpServletRequest request) {
        if (request == null) {
            return "unknown";
        }
        String remote = request.getRemoteAddr();
        if (remote == null || remote.isBlank()) {
            return "unknown";
        }
        if (trustedProxies == null || trustedProxies.isEmpty() || !isTrusted(remote)) {
            return remote;
        }
        String xff = request.getHeader("X-Forwarded-For");
        if (xff != null && !xff.isBlank()) {
            String[] parts = xff.split(",");
            String fallbackFirst = null;
            for (int i = parts.length - 1; i >= 0; i--) {
                String ip = parts[i].trim();
                if (!isIpLiteral(ip)) {
                    continue;
                }
                fallbackFirst = ip;
                if (!isTrusted(ip)) {
                    return ip;
                }
            }
            if (fallbackFirst != null) {
                return fallbackFirst;
            }
        }
        String xri = request.getHeader("X-Real-IP");
        if (xri != null && isIpLiteral(xri.trim())) {
            return xri.trim();
        }
        return remote;
    }

    private boolean isTrusted(String ip) {
        if (!isIpLiteral(ip)) {
            return false;
        }
        for (String rule : trustedProxies) {
            if (rule == null || rule.isBlank()) {
                continue;
            }
            String trimmed = rule.trim();
            if (trimmed.equals(ip)) {
                return true;
            }
            if (trimmed.contains("/") && cidrMatches(trimmed, ip)) {
                return true;
            }
        }
        return false;
    }

    private static boolean cidrMatches(String cidr, String ip) {
        try {
            String[] parts = cidr.split("/", 2);
            if (!isIpLiteral(parts[0]) || !isIpLiteral(ip)) {
                return false;
            }
            int prefixLen = Integer.parseInt(parts[1]);
            byte[] net = InetAddress.getByName(parts[0]).getAddress();
            byte[] addr = InetAddress.getByName(ip).getAddress();
            if (net.length != addr.length || prefixLen < 0 || prefixLen > net.length * 8) {
                return false;
            }
            int fullBytes = prefixLen / 8;
            int remBits = prefixLen % 8;
            for (int i = 0; i < fullBytes; i++) {
                if (net[i] != addr[i]) {
                    return false;
                }
            }
            if (remBits > 0) {
                int mask = (0xFF << (8 - remBits)) & 0xFF;
                return (net[fullBytes] & mask) == (addr[fullBytes] & mask);
            }
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    /**
     * Syntactic IPv4/IPv6 literal check so {@link InetAddress#getByName} never performs
     * a blocking DNS lookup on untrusted {@code X-Forwarded-For} header values.
     */
    static boolean isIpLiteral(String s) {
        if (s == null || s.isEmpty() || s.length() > 45) {
            return false;
        }
        if (s.indexOf(':') >= 0) {
            // IPv6 literal: hex digits, colons, optional embedded IPv4 dots
            for (int i = 0; i < s.length(); i++) {
                char c = s.charAt(i);
                boolean hex = (c >= '0' && c <= '9')
                        || (c >= 'a' && c <= 'f')
                        || (c >= 'A' && c <= 'F');
                if (!hex && c != ':' && c != '.') {
                    return false;
                }
            }
            return true;
        }
        // IPv4 literal: exactly 4 decimal octets in 0..255
        String[] octets = s.split("\\.", -1);
        if (octets.length != 4) {
            return false;
        }
        for (String o : octets) {
            if (o.isEmpty() || o.length() > 3) {
                return false;
            }
            int val = 0;
            for (int i = 0; i < o.length(); i++) {
                char c = o.charAt(i);
                if (c < '0' || c > '9') {
                    return false;
                }
                val = val * 10 + (c - '0');
            }
            if (val > 255) {
                return false;
            }
        }
        return true;
    }
}

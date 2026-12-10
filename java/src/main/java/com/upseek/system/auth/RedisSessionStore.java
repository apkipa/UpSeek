package com.upseek.system.auth;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.UpseekProperties;
import java.security.SecureRandom;
import java.time.Duration;
import java.time.Instant;
import java.util.HexFormat;
import java.util.List;
import java.util.ArrayList;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Qualifier;
import org.springframework.data.redis.core.Cursor;
import org.springframework.data.redis.core.ScanOptions;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.stereotype.Service;

/**
 * Redis session store backed by redis-core ({@code upseek:sess:{id}}),
 * byte-for-byte compatible with Go's {@code internal/auth/session.go}.
 */
@Service
public class RedisSessionStore {

    public static final String SESSION_COOKIE = "upseek_session";
    private static final String PREFIX = "upseek:sess:";
    private static final SecureRandom RNG = new SecureRandom();
    private static final HexFormat HEX = HexFormat.of();
    private static final Logger log = LoggerFactory.getLogger(RedisSessionStore.class);

    public record StoredSession(long userId, String username, String role, long issuedAt) {}

    private final StringRedisTemplate coreRedis;
    private final ObjectMapper mapper;
    private final Duration ttl;

    public RedisSessionStore(
            @Qualifier("coreRedisTemplate") StringRedisTemplate coreRedis,
            ObjectMapper mapper,
            UpseekProperties props) {
        this.coreRedis = coreRedis;
        this.mapper = mapper;
        this.ttl = props.getSession().getTtl();
    }

    public Duration ttl() {
        return ttl;
    }

    public String create(long userId, String username, String role) {
        byte[] raw = new byte[32];
        RNG.nextBytes(raw);
        String sid = HEX.formatHex(raw);
        StoredSession sess = new StoredSession(userId, username, role, Instant.now().getEpochSecond());
        try {
            String json = mapper.writeValueAsString(sess);
            coreRedis.opsForValue().set(PREFIX + sid, json, ttl);
            return sid;
        } catch (Exception e) {
            throw new IllegalStateException("create session failed", e);
        }
    }

    public SessionPrincipal get(String sid) {
        if (sid == null || sid.isBlank()) {
            return null;
        }
        try {
            String raw = coreRedis.opsForValue().get(PREFIX + sid);
            if (raw == null || raw.isBlank()) {
                return null;
            }
            StoredSession sess = mapper.readValue(raw, StoredSession.class);
            UserRole role = UserRole.parse(sess.role());
            if (sess.userId() <= 0 || role == null) {
                return null;
            }
            return new SessionPrincipal(sid, sess.userId(), sess.username(), role);
        } catch (Exception e) {
            log.warn("read session failed sid_len={} err={}", sid.length(), e.getMessage());
            return null;
        }
    }

    public void delete(String sid) {
        if (sid == null || sid.isBlank()) {
            return;
        }
        coreRedis.delete(PREFIX + sid);
    }

    public int deleteUser(long userId) {
        return deleteUserExcept(userId, null);
    }

    public int deleteUserExcept(long userId, String keepSessionId) {
        String keepKey = (keepSessionId != null && !keepSessionId.isBlank()) ? PREFIX + keepSessionId : "";
        List<String> toDelete = new ArrayList<>();
        ScanOptions opts = ScanOptions.scanOptions().match(PREFIX + "*").count(200).build();
        try (Cursor<String> cursor = coreRedis.scan(opts)) {
            while (cursor.hasNext()) {
                String key = cursor.next();
                if (key.equals(keepKey)) {
                    continue;
                }
                String raw = coreRedis.opsForValue().get(key);
                if (raw == null) {
                    continue;
                }
                try {
                    StoredSession sess = mapper.readValue(raw, StoredSession.class);
                    if (sess.userId() == userId) {
                        toDelete.add(key);
                    }
                } catch (Exception ignored) {
                    // ignore malformed entry
                }
            }
        }
        int deleted = 0;
        for (String key : toDelete) {
            if (Boolean.TRUE.equals(coreRedis.delete(key))) {
                deleted++;
            }
        }
        return deleted;
    }
}

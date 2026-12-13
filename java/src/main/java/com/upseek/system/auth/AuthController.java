package com.upseek.system.auth;

import com.baomidou.mybatisplus.core.conditions.query.LambdaQueryWrapper;
import com.baomidou.mybatisplus.core.conditions.update.LambdaUpdateWrapper;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.core.UpseekProperties;
import com.upseek.dal.entity.SysUserEntity;
import com.upseek.dal.mapper.SysUserMapper;
import com.upseek.system.ratelimit.RateLimitService;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.nio.charset.StandardCharsets;
import java.time.Instant;
import java.util.LinkedHashMap;
import java.util.Map;
import org.springframework.http.HttpHeaders;
import org.springframework.http.ResponseCookie;
import org.springframework.security.crypto.password.PasswordEncoder;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/auth")
public class AuthController {

    private static final int MAX_BCRYPT_BYTES = 72;

    public record LoginRequest(String username, String password) {}

    public record ChangePasswordRequest(String currentPassword, String newPassword) {}

    private final SysUserMapper userMapper;
    private final PasswordEncoder passwordEncoder;
    private final RedisSessionStore sessionStore;
    private final RateLimitService rateLimit;
    private final boolean cookieSecure;

    public AuthController(
            SysUserMapper userMapper,
            PasswordEncoder passwordEncoder,
            RedisSessionStore sessionStore,
            RateLimitService rateLimit,
            UpseekProperties props) {
        this.userMapper = userMapper;
        this.passwordEncoder = passwordEncoder;
        this.sessionStore = sessionStore;
        this.rateLimit = rateLimit;
        this.cookieSecure = props.getHttp().isCookieSecure();
    }

    @PostMapping("/login")
    public Map<String, Object> login(
            @RequestBody LoginRequest req,
            HttpServletRequest request,
            HttpServletResponse response) {
        rateLimit.enforce("login", request, response);
        if (req == null
                || req.username() == null
                || req.username().isEmpty()
                || req.password() == null
                || req.password().isEmpty()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        SysUserEntity user = userMapper.selectOne(
                new LambdaQueryWrapper<SysUserEntity>().eq(SysUserEntity::getUsername, req.username()));
        if (user == null) {
            throw new ApiException(401, ErrorCodes.INVALID_CREDENTIALS);
        }
        if (!"ACTIVE".equals(user.getStatus())) {
            throw new ApiException(403, "account_disabled");
        }
        if (req.password().getBytes(StandardCharsets.UTF_8).length > MAX_BCRYPT_BYTES
                || !passwordEncoder.matches(req.password(), user.getPasswordHash())) {
            throw new ApiException(401, ErrorCodes.INVALID_CREDENTIALS);
        }

        String sid;
        try {
            sid = sessionStore.create(user.getId(), user.getUsername(), user.getRole());
        } catch (Exception e) {
            throw new ApiException(500, "session_error", e);
        }

        ResponseCookie cookie = ResponseCookie.from(RedisSessionStore.SESSION_COOKIE, sid)
                .httpOnly(true)
                .secure(cookieSecure)
                .path("/")
                .sameSite("Lax")
                .maxAge(sessionStore.ttl())
                .build();
        response.addHeader(HttpHeaders.SET_COOKIE, cookie.toString());

        Map<String, Object> userBody = new LinkedHashMap<>();
        userBody.put("id", user.getId());
        userBody.put("username", user.getUsername());
        userBody.put("role", user.getRole());
        userBody.put("status", user.getStatus());
        userBody.put("created_at", formatUtc(user.getCreatedAt()));
        return Map.of("session_id", sid, "user", userBody);
    }

    @PostMapping("/logout")
    public Map<String, Object> logout(HttpServletResponse response) {
        SessionPrincipal principal = SessionPrincipal.current();
        if (principal != null && principal.sessionId() != null) {
            sessionStore.delete(principal.sessionId());
        }
        ResponseCookie cookie = ResponseCookie.from(RedisSessionStore.SESSION_COOKIE, "")
                .httpOnly(true)
                .secure(cookieSecure)
                .path("/")
                .sameSite("Lax")
                .maxAge(0)
                .build();
        response.addHeader(HttpHeaders.SET_COOKIE, cookie.toString());
        return Map.of("ok", true);
    }

    @GetMapping("/me")
    public Map<String, Object> me() {
        SessionPrincipal principal = requirePrincipal();
        SysUserEntity user = userMapper.selectById(principal.userId());
        if (user == null || !"ACTIVE".equals(user.getStatus())) {
            throw new ApiException(401, ErrorCodes.UNAUTHORIZED);
        }
        Map<String, Object> out = new LinkedHashMap<>();
        out.put("id", principal.userId());
        out.put("username", principal.username());
        out.put("role", principal.role().name());
        out.put("status", user.getStatus());
        out.put("created_at", formatUtc(user.getCreatedAt()));
        return out;
    }

    @PostMapping("/password")
    public Map<String, Object> changePassword(@RequestBody ChangePasswordRequest req) {
        if (req == null
                || req.currentPassword() == null
                || req.currentPassword().isEmpty()
                || req.newPassword() == null
                || req.newPassword().isEmpty()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (req.newPassword().length() < 8) {
            throw new ApiException(400, ErrorCodes.WEAK_PASSWORD);
        }
        if (req.newPassword().getBytes(StandardCharsets.UTF_8).length > MAX_BCRYPT_BYTES) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST, Map.of("detail", "密码不能超过 72 字节"));
        }
        if (req.newPassword().equals(req.currentPassword())) {
            throw new ApiException(400, "same_password");
        }
        SessionPrincipal principal = requirePrincipal();
        SysUserEntity user = userMapper.selectById(principal.userId());
        if (user == null || !"ACTIVE".equals(user.getStatus())) {
            throw new ApiException(401, ErrorCodes.UNAUTHORIZED);
        }
        if (req.currentPassword().getBytes(StandardCharsets.UTF_8).length > MAX_BCRYPT_BYTES
                || !passwordEncoder.matches(req.currentPassword(), user.getPasswordHash())) {
            throw new ApiException(400, "invalid_current_password");
        }

        String newHash = passwordEncoder.encode(req.newPassword());
        int revoked;
        try {
            revoked = sessionStore.deleteUserExcept(principal.userId(), principal.sessionId());
        } catch (Exception e) {
            throw new ApiException(500, "session_revoke_failed", e);
        }
        userMapper.update(
                null,
                new LambdaUpdateWrapper<SysUserEntity>()
                        .eq(SysUserEntity::getId, principal.userId())
                        .set(SysUserEntity::getPasswordHash, newHash)
                        .set(SysUserEntity::getUpdatedAt, Instant.now()));
        return Map.of("ok", true, "revoked_sessions", revoked);
    }

    @PostMapping("/sessions/revoke-others")
    public Map<String, Object> revokeOtherSessions() {
        SessionPrincipal principal = requirePrincipal();
        int revoked;
        try {
            revoked = sessionStore.deleteUserExcept(principal.userId(), principal.sessionId());
        } catch (Exception e) {
            throw new ApiException(500, "session_revoke_failed", e);
        }
        return Map.of("ok", true, "revoked_sessions", revoked);
    }

    private static SessionPrincipal requirePrincipal() {
        SessionPrincipal p = SessionPrincipal.current();
        if (p == null || p.userId() <= 0 || p.sessionId() == null || p.sessionId().isEmpty()) {
            throw new ApiException(401, ErrorCodes.UNAUTHORIZED);
        }
        return p;
    }

    private static String formatUtc(Instant t) {
        return t == null ? "" : t.toString();
    }
}

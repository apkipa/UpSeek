package com.upseek.system.auth;

import com.baomidou.mybatisplus.core.conditions.query.LambdaQueryWrapper;
import com.upseek.core.ApiException;
import com.upseek.core.ErrorCodes;
import com.upseek.dal.entity.SysUserEntity;
import com.upseek.dal.mapper.SysUserMapper;
import java.nio.charset.StandardCharsets;
import java.time.Instant;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.security.access.prepost.PreAuthorize;
import org.springframework.security.crypto.password.PasswordEncoder;
import org.springframework.transaction.support.TransactionTemplate;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PatchMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/api/v1/users")
@PreAuthorize("hasRole('ADMIN')")
public class UserController {

    private static final int MAX_BCRYPT_BYTES = 72;

    public record UserView(long id, String username, String role, String status, String createdAt) {}

    public record CreateUserRequest(String username, String password, String role) {}

    public record UpdateUserRequest(String status, String role, String password, boolean revokeSessions) {}

    private final SysUserMapper userMapper;
    private final PasswordEncoder passwordEncoder;
    private final RedisSessionStore sessionStore;
    private final TransactionTemplate txTemplate;

    public UserController(
            SysUserMapper userMapper,
            PasswordEncoder passwordEncoder,
            RedisSessionStore sessionStore,
            TransactionTemplate txTemplate) {
        this.userMapper = userMapper;
        this.passwordEncoder = passwordEncoder;
        this.sessionStore = sessionStore;
        this.txTemplate = txTemplate;
    }

    @GetMapping
    public Map<String, Object> list(
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "20") int size,
            @RequestParam(defaultValue = "") String q) {
        int safePage = Math.max(page, 1);
        int safeSize = (size < 1 || size > 100) ? 20 : size;
        long offset = (long) (safePage - 1) * safeSize;
        String query = q == null ? "" : q.trim();

        LambdaQueryWrapper<SysUserEntity> countWrapper = new LambdaQueryWrapper<>();
        if (!query.isEmpty()) {
            countWrapper.like(SysUserEntity::getUsername, query);
        }
        long total = userMapper.selectCount(countWrapper);

        LambdaQueryWrapper<SysUserEntity> listWrapper = new LambdaQueryWrapper<>();
        if (!query.isEmpty()) {
            listWrapper.like(SysUserEntity::getUsername, query);
        }
        listWrapper.orderByAsc(SysUserEntity::getId).last("LIMIT " + safeSize + " OFFSET " + offset);
        List<UserView> items = userMapper.selectList(listWrapper).stream()
                .map(u -> new UserView(
                        u.getId(),
                        u.getUsername(),
                        u.getRole(),
                        u.getStatus(),
                        formatUtc(u.getCreatedAt())))
                .toList();
        return Map.of("items", items, "total", total, "page", safePage, "size", safeSize);
    }

    @PostMapping
    public ResponseEntity<Map<String, Object>> create(@RequestBody CreateUserRequest req) {
        if (req == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        String username = req.username() == null ? "" : req.username().trim();
        if (username.isEmpty() || username.length() > 64) {
            throw new ApiException(400, "invalid_username");
        }
        if (req.password() == null || req.password().length() < 8) {
            throw new ApiException(400, ErrorCodes.WEAK_PASSWORD);
        }
        if (req.password().getBytes(StandardCharsets.UTF_8).length > MAX_BCRYPT_BYTES) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST, Map.of("detail", "密码不能超过 72 字节"));
        }
        String roleStr = req.role() == null || req.role().isBlank()
                ? "MEMBER"
                : req.role().trim().toUpperCase(Locale.ROOT);
        if (UserRole.parse(roleStr) == null) {
            throw new ApiException(400, "invalid_role");
        }
        SysUserEntity entity = new SysUserEntity();
        entity.setUsername(username);
        entity.setPasswordHash(passwordEncoder.encode(req.password()));
        entity.setRole(roleStr);
        entity.setStatus("ACTIVE");
        try {
            userMapper.insert(entity);
        } catch (DuplicateKeyException e) {
            throw new ApiException(409, "username_taken");
        }
        return ResponseEntity.status(HttpStatus.CREATED)
                .body(Map.of(
                        "id", entity.getId(),
                        "username", username,
                        "role", roleStr,
                        "status", "ACTIVE"));
    }

    @PatchMapping("/{id}")
    public Map<String, Object> update(@PathVariable long id, @RequestBody UpdateUserRequest req) {
        if (id <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        if (req == null) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        String status = req.status() == null ? "" : req.status().trim().toUpperCase(Locale.ROOT);
        String role = req.role() == null ? "" : req.role().trim().toUpperCase(Locale.ROOT);
        String password = req.password() == null ? "" : req.password();
        if (status.isEmpty() && role.isEmpty() && password.isEmpty() && !req.revokeSessions()) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST);
        }
        if (!status.isEmpty() && !status.equals("ACTIVE") && !status.equals("DISABLED")) {
            throw new ApiException(400, "invalid_status");
        }
        if (!role.isEmpty() && UserRole.parse(role) == null) {
            throw new ApiException(400, "invalid_role");
        }
        if (!password.isEmpty() && password.length() < 8) {
            throw new ApiException(400, ErrorCodes.WEAK_PASSWORD);
        }
        if (!password.isEmpty() && password.getBytes(StandardCharsets.UTF_8).length > MAX_BCRYPT_BYTES) {
            throw new ApiException(400, ErrorCodes.INVALID_REQUEST, Map.of("detail", "密码不能超过 72 字节"));
        }
        String newHash = password.isEmpty() ? null : passwordEncoder.encode(password);
        SessionPrincipal self = SessionPrincipal.current();

        record UpdateOutcome(String status, String role, boolean shouldRevoke) {}

        UpdateOutcome outcome = txTemplate.execute(tx -> {
            SysUserEntity cur = userMapper.selectByIdForUpdate(id);
            if (cur == null) {
                throw new ApiException(404, ErrorCodes.NOT_FOUND);
            }
            boolean statusChanged = !status.isEmpty() && !status.equals(cur.getStatus());
            boolean roleChanged = !role.isEmpty() && !role.equals(cur.getRole());
            boolean passwordChanged = newHash != null;

            if (self != null && self.userId() == id) {
                if (statusChanged && "DISABLED".equals(status)) {
                    throw new ApiException(400, "cannot_disable_self");
                }
                if (roleChanged) {
                    throw new ApiException(400, "cannot_change_own_role");
                }
                if (req.revokeSessions()) {
                    throw new ApiException(400, "cannot_revoke_self");
                }
                if (passwordChanged) {
                    throw new ApiException(400, "use_account_password");
                }
            }

            if ("ADMIN".equals(cur.getRole()) && "ACTIVE".equals(cur.getStatus())) {
                boolean losesAdmin = (statusChanged && !"ACTIVE".equals(status))
                        || (roleChanged && !"ADMIN".equals(role));
                if (losesAdmin && userMapper.countActiveAdmins() <= 1) {
                    throw new ApiException(409, "last_admin");
                }
            }

            if (statusChanged) {
                cur.setStatus(status);
            }
            if (roleChanged) {
                cur.setRole(role);
            }
            if (passwordChanged) {
                cur.setPasswordHash(newHash);
            }
            if (statusChanged || roleChanged || passwordChanged) {
                cur.setUpdatedAt(Instant.now());
                userMapper.updateById(cur);
            }
            boolean revoke = (statusChanged && "DISABLED".equals(status))
                    || roleChanged
                    || passwordChanged
                    || req.revokeSessions();
            return new UpdateOutcome(cur.getStatus(), cur.getRole(), revoke);
        });

        if (outcome != null && outcome.shouldRevoke()) {
            sessionStore.deleteUser(id);
        }
        return Map.of(
                "id", id,
                "status", outcome != null ? outcome.status() : status,
                "role", outcome != null ? outcome.role() : role);
    }

    @DeleteMapping("/{id}")
    public Map<String, Object> delete(@PathVariable long id) {
        if (id <= 0) {
            throw new ApiException(400, "invalid_id");
        }
        SessionPrincipal self = SessionPrincipal.current();
        if (self != null && self.userId() == id) {
            throw new ApiException(400, "cannot_delete_self");
        }
        txTemplate.executeWithoutResult(tx -> {
            SysUserEntity cur = userMapper.selectByIdForUpdate(id);
            if (cur == null) {
                throw new ApiException(404, ErrorCodes.NOT_FOUND);
            }
            if ("ADMIN".equals(cur.getRole()) && "ACTIVE".equals(cur.getStatus())) {
                if (userMapper.countActiveAdmins() <= 1) {
                    throw new ApiException(409, "last_admin");
                }
            }
            userMapper.deleteById(id);
        });
        sessionStore.deleteUser(id);
        return Map.of("deleted", id);
    }

    static String formatUtc(Instant t) {
        return t == null ? "" : t.toString();
    }
}

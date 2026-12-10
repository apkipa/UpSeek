package com.upseek.system.auth;

import com.upseek.core.UpseekProperties;
import com.upseek.dal.entity.SysUserEntity;
import com.upseek.dal.mapper.SysUserMapper;
import java.security.SecureRandom;
import java.util.HexFormat;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;
import org.springframework.security.crypto.password.PasswordEncoder;
import org.springframework.stereotype.Component;

/**
 * Seeds the initial ADMIN user on a brand-new empty {@code sys_user} table
 * (matching Go's {@code db.BootstrapAdmin}). No-op when any user already exists.
 */
@Component
public class AdminBootstrap {

    private static final Logger log = LoggerFactory.getLogger(AdminBootstrap.class);
    private static final SecureRandom RNG = new SecureRandom();
    private static final HexFormat HEX = HexFormat.of();

    private final SysUserMapper userMapper;
    private final PasswordEncoder passwordEncoder;
    private final UpseekProperties props;

    public AdminBootstrap(SysUserMapper userMapper, PasswordEncoder passwordEncoder, UpseekProperties props) {
        this.userMapper = userMapper;
        this.passwordEncoder = passwordEncoder;
        this.props = props;
    }

    @EventListener(ApplicationReadyEvent.class)
    public void bootstrapIfEmpty() {
        long existing = userMapper.selectCount(null);
        if (existing > 0) {
            return;
        }
        String username = props.getAdmin().getUsername();
        if (username == null || username.isBlank()) {
            username = "admin";
        }
        String password = props.getAdmin().getPassword();
        boolean generated = false;
        if (password == null || password.isBlank()) {
            byte[] buf = new byte[12];
            RNG.nextBytes(buf);
            password = HEX.formatHex(buf);
            generated = true;
        } else if (password.length() < 8) {
            throw new IllegalArgumentException("upseek.admin.password must be at least 8 characters");
        }
        SysUserEntity admin = new SysUserEntity();
        admin.setUsername(username.trim());
        admin.setPasswordHash(passwordEncoder.encode(password));
        admin.setRole("ADMIN");
        admin.setStatus("ACTIVE");
        try {
            userMapper.insert(admin);
            if (generated) {
                log.warn("bootstrapped initial admin user={} generated_password={}", username, password);
            } else {
                log.info("bootstrapped initial admin user={}", username);
            }
        } catch (Exception e) {
            // Another concurrent instance won the bootstrap race
            if (userMapper.selectCount(null) == 0) {
                throw e;
            }
        }
    }
}

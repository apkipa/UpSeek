package com.upseek.system.auth;

import org.springframework.security.core.Authentication;
import org.springframework.security.core.context.SecurityContextHolder;

public record SessionPrincipal(String sessionId, long userId, String username, UserRole role) {

    public static SessionPrincipal current() {
        Authentication auth = SecurityContextHolder.getContext().getAuthentication();
        if (auth != null && auth.getPrincipal() instanceof SessionPrincipal p) {
            return p;
        }
        return null;
    }
}

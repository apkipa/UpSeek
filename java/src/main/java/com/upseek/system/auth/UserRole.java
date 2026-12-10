package com.upseek.system.auth;

/**
 * RBAC roles ordered by privilege rank, aligned with DESIGN_v2 §1.2.
 */
public enum UserRole {
    VIEWER(1),
    MEMBER(2),
    ADMIN(3);

    private final int rank;

    UserRole(int rank) {
        this.rank = rank;
    }

    public int rank() {
        return rank;
    }

    public boolean atLeast(UserRole required) {
        return this.rank >= required.rank;
    }

    public static UserRole parse(String raw) {
        if (raw == null) {
            return null;
        }
        return switch (raw.trim().toUpperCase()) {
            case "VIEWER" -> VIEWER;
            case "MEMBER" -> MEMBER;
            case "ADMIN" -> ADMIN;
            default -> null;
        };
    }
}

package com.upseek.search;

public class BadQueryImageException extends RuntimeException {
    public BadQueryImageException(String message) {
        super(message);
    }

    public BadQueryImageException(String message, Throwable cause) {
        super(message, cause);
    }
}

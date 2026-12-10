package com.upseek.storage;

/**
 * Thrown when {@link ObjGcService#disarmStaged(String...)} finds that a staged
 * key was already reaped by the online GC sweeper before business commit.
 */
public class NotStagedException extends RuntimeException {

    public NotStagedException(String key) {
        super("staged object missing from obj_gc_queue (already reaped): " + key);
    }
}

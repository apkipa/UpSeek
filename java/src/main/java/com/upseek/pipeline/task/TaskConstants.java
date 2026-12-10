package com.upseek.pipeline.task;

/**
 * Task DAG types, execution statuses, and video track statuses aligned with
 * DESIGN_v2 §6.1 and golang/internal/tasks.
 */
public final class TaskConstants {

    private TaskConstants() {}

    public static final String TYPE_FETCH = "FETCH";
    public static final String TYPE_DEMUX = "DEMUX";
    public static final String TYPE_ASR = "ASR";
    public static final String TYPE_SPRITE = "SPRITE";
    public static final String TYPE_VISUAL = "VISUAL";
    public static final String TYPE_SUMMARY = "SUMMARY";

    public static final String STATUS_WAITING = "WAITING";
    public static final String STATUS_PENDING = "PENDING";
    public static final String STATUS_RUNNING = "RUNNING";
    public static final String STATUS_FAILED = "FAILED";
    public static final String STATUS_DONE = "DONE";
    public static final String STATUS_CANCELLED = "CANCELLED";

    public static final String TRACK_PENDING = "PENDING";
    public static final String TRACK_READY = "READY";
    public static final String TRACK_EMPTY = "EMPTY";

    public static boolean isTerminal(String status) {
        return STATUS_DONE.equals(status)
                || STATUS_FAILED.equals(status)
                || STATUS_CANCELLED.equals(status);
    }

    public static boolean isSettleable(String status) {
        return STATUS_PENDING.equals(status) || STATUS_RUNNING.equals(status);
    }
}

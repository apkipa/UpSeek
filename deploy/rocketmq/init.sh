#!/bin/sh
set -eu

cd /home/rocketmq/rocketmq-5.5.0/bin

NS=rmqnamesrv:9876
CLUSTER=DefaultCluster

# mqadmin exits 0 even when the admin command fails, so surface the exception
# text instead of silently leaving the broker half-initialized.
run_mqadmin() {
  output=$(sh mqadmin "$@" 2>&1)
  code=$?
  printf '%s\n' "$output"
  if [ "$code" -ne 0 ]; then
    return "$code"
  fi
  case "$output" in
    *Exception*|*"connect to  failed"*)
      return 1
      ;;
  esac
  return 0
}

# gRPC producers validate routes at startup and consumers in local mode do not
# auto-create topic routes, so every topic and subscription group is provisioned
# here before the Go process starts.
run_mqadmin updateTopic -n "$NS" -c "$CLUSTER" -t UPSEEK_INGEST_TASK
run_mqadmin updateTopic -n "$NS" -c "$CLUSTER" -t UPSEEK_RETRY_TASK -a +message.type=DELAY

groups="CG_GO_MEDIA CG_GO_ASR CG_GO_INDEX CG_GO_VISUAL CG_GO_SUMMARY CG_GO_ORCH CG_GO_DLQ"
for group in $groups; do
  run_mqadmin updateSubGroup -n "$NS" -c "$CLUSTER" -g "$group"
done

# The DLQ SimpleConsumer subscribes to all six %DLQ% topics at once; a missing
# topic makes Start fail, so they must exist even before the first dead letter.
for group in $groups; do
  if [ "$group" = "CG_GO_DLQ" ]; then
    continue
  fi
  run_mqadmin updateTopic -n "$NS" -c "$CLUSTER" -t "%DLQ%$group"
done

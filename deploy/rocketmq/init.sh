#!/bin/sh
set -eu

cd /home/rocketmq/rocketmq-5.5.0/bin

NS=rmqnamesrv:9876
CLUSTER=DefaultCluster

# mqadmin exits 0 even when the admin command fails, so surface the exception
# text instead of silently leaving the broker half-initialized. 批量命令（5.5.0）
# 失败时也只打一行 "[error] ..." 加 usage、退出码仍是 0，所以 "[error]" 同样算失败。
run_mqadmin() {
  output=$(sh mqadmin "$@" 2>&1)
  code=$?
  printf '%s\n' "$output"
  if [ "$code" -ne 0 ]; then
    return "$code"
  fi
  case "$output" in
    *"[error]"*|*Exception*|*"connect to  failed"*)
      return 1
      ;;
  esac
  return 0
}

retry_mqadmin() {
  attempt=0
  while :; do
    if run_mqadmin "$@"; then
      return 0
    fi
    attempt=$((attempt + 1))
    if [ "$attempt" -ge 3 ]; then
      return 1
    fi
    printf '%s: attempt %s failed, retrying\n' "$1" "$attempt"
    sleep 2
  done
}

# gRPC producers validate routes at startup and consumers in local mode do not
# auto-create topic routes, so every topic and subscription group is provisioned
# here before the Go process starts.
#
# 每次 `sh mqadmin` 都是一次完整 JVM 启动（tools.sh 里 -Xms1g，冷页缓存实测 3.6s）；
# 逐条建 2 个业务 topic + 6 个死信 topic + 7 个订阅组 = 15 次 JVM ≈ 55s 启动尾部。
# updateTopicList / updateSubGroupList 读 JSON 数组、一次 RPC 提交整批（加上下方绕过上游
# 早退缺陷的 topicList 预筛，全流程只需 2~3 次 JVM 启动）。
#
# 走 -c（经 namesrv 解析集群）而不是直连 -b 127.0.0.1:10911：直连可以省掉 broker 首次
# 注册前的等待，但会在 broker 尚未注册时建 topic，且只有单 broker 才成立。注册延迟本身
# （BrokerController 定时注册任务硬编码 10s 初始延迟）是 5.5 的既有行为，这里选择接受它，
# 由 compose 的 broker 健康检查（mqadmin clusterList）保证「注册已完成」后才跑本脚本。
#
# topics.json 里 UPSEEK_RETRY_TASK 的属性写成 "+message.type"：AttributeUtil 在建/改两条路径
# 都把 attributes 当补丁指令解析（仅接受 "+"/"-" 前缀，裸键分别报 "only add attribute is
# supported while creating topic" / "wrong format key"），入库时自动剥去 "+"。
#
# topics.json 另含六个 %DLQ% 死信 topic：CG_GO_DLQ 启动时一次订阅全部，
# 缺任一路由消费者就整体接不进来，所以首个死信出现前也必须存在。
#
# RocketMQ 5.3.0~5.5.1 上游 Bug（AdminBrokerProcessor#updateAndCreateTopicList，已提
# apache/rocketmq#11519 / PR #11520，待后续镜像发版合入后可删去下方预筛回退直调）：
# 遍历批量列表时只要遇到第一个已存在且配置完全相同的 Topic（如排首位的 UPSEEK_INGEST_TASK），
# 就会直接 `return response;` 提前退出整个方法，跳过后续所有新增 Topic，且客户端仍打印
# "submit batch ... success"。因此先拉取已注册 Topic 名称集合，仅对缺失项提交 updateTopicList
# （注意：按名称过滤仅覆盖新增 Topic；若需修改已有 Topic 的队列数/属性，请手工执行 mqadmin updateTopic）。
filter_missing_topics() {
  existing_file="$1"
  src_file="$2"
  out_file="$3"
  awk -v existing_file="$existing_file" '
    BEGIN {
      while ((getline line < existing_file) > 0) {
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", line)
        if (line != "") seen[line] = 1
      }
      close(existing_file)
      in_str = 0; esc = 0; depth = 0; buf = ""; count = 0
      printf "[\n"
    }
    {
      s = $0 "\n"
      n = length(s)
      for (i = 1; i <= n; i++) {
        c = substr(s, i, 1)
        if (depth > 0) buf = buf c
        if (in_str) {
          if (esc) { esc = 0 }
          else if (c == "\\") { esc = 1 }
          else if (c == "\"") { in_str = 0 }
        } else {
          if (c == "\"") { in_str = 1 }
          else if (c == "{") {
            if (depth == 0) buf = "{"
            depth++
          } else if (c == "}") {
            depth--
            if (depth == 0) {
              t = buf
              if (match(t, /"topicName"[[:space:]]*:[[:space:]]*"[^"]+"/)) {
                kv = substr(t, RSTART, RLENGTH)
                sub(/^"topicName"[[:space:]]*:[[:space:]]*"/, "", kv)
                sub(/"$/, "", kv)
                if (!(kv in seen)) {
                  if (count > 0) printf ",\n"
                  printf "%s", buf
                  count++
                }
              }
              buf = ""
            }
          }
        }
      }
    }
    END {
      printf "\n]\n"
      exit (count > 0 ? 0 : 10)
    }
  ' "$src_file" > "$out_file"
}

retry_mqadmin topicList -n "$NS" > /tmp/existing_topics.txt
rc=0
filter_missing_topics /tmp/existing_topics.txt /etc/rocketmq/topics.json /tmp/missing_topics.json || rc=$?
if [ "$rc" -eq 0 ]; then
  retry_mqadmin updateTopicList -n "$NS" -c "$CLUSTER" -f /tmp/missing_topics.json
elif [ "$rc" -eq 10 ]; then
  printf 'all topics in topics.json already registered; skipping updateTopicList\n'
else
  exit "$rc"
fi

retry_mqadmin updateSubGroupList -n "$NS" -c "$CLUSTER" -f /etc/rocketmq/groups.json

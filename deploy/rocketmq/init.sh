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
# updateTopicList / updateSubGroupList 读 JSON 数组、一次 RPC 提交整批，
# 整轮初始化因此只剩两次 JVM 启动。
#
# 走 -c（经 namesrv 解析集群）而不是直连 -b 127.0.0.1:10911：直连可以省掉 broker 首次
# 注册前的等待，但会在 broker 尚未注册时建 topic，且只有单 broker 才成立。注册延迟本身
# （BrokerController 定时注册任务硬编码 10s 初始延迟）是 5.5 的既有行为，这里选择接受它，
# 由 compose 的 broker 健康检查（mqadmin clusterList）保证「注册已完成」后才跑本脚本。
#
# topics.json 里 UPSEEK_RETRY_TASK 的属性写成 "+message.type"：broker 只有在新建 topic 时
# 才接受带 "+"（add）前缀的属性键，不带前缀的键在 topic 不存在时会被 "only add attribute is
# supported while creating topic" 直接拒掉。写成 "+" 前缀后建/改两条路径都幂等。
#
# topics.json 另含六个 %DLQ% 死信 topic：CG_GO_DLQ 启动时一次订阅全部，
# 缺任一路由消费者就整体接不进来，所以首个死信出现前也必须存在。
retry_mqadmin updateTopicList -n "$NS" -c "$CLUSTER" -f /etc/rocketmq/topics.json
retry_mqadmin updateSubGroupList -n "$NS" -c "$CLUSTER" -f /etc/rocketmq/groups.json

# Apache RocketMQ 5.x Local Proxy `ChangeInvisibleDuration` 句柄 `startOffset` 错位缺陷备忘

> 记录日期：2026-11-15
> 影响版本：`apache/rocketmq` `5.0.0` ~ `5.5.x` 及当前上游 `develop` 主干（引入于 2022-05-23 commit `41e5cdafe862e94429f39984b37cf92f407d2b3e`，`[ISSUE #3949] Complete LocalMessageService`）
> 当前状态：UpSeek 已将 Compose 部署切换为官方主干 Cluster Mode（独立 `rmqbroker` + `rmqproxy`），移除了客户端私有句柄修补逻辑；上游已提交 Issue [`apache/rocketmq#11694`](https://github.com/apache/rocketmq/issues/11694) 与修复 PR [`apache/rocketmq#11695`](https://github.com/apache/rocketmq/pull/11695)。

---

## 1. 现象与复现条件

当满足以下三个条件时，每调用一次 gRPC `ChangeInvisibleDuration` 续租，都会在不可见时间到期后向 `%RETRY%<Group>_<Topic>` 裂变出一条**无法被 Ack 消除**的重复重投消息：

1. **部署模式为 Proxy Local Mode**：通过 `mqbroker --enable-proxy`（或 `ProxyConfig.proxyMode = "LOCAL"`）单进程合跑 Broker 与 Proxy，且未开启默认关闭的 `popConsumerKVServiceEnable`；
2. **消息满足 `startOffset != offset`**：
   - 场景 A：同一个 Topic 下混发多种 Tag（例如 `UPSEEK_INGEST_TASK` 同时承载 `FETCH_MEDIA`、`EMBED_VISUAL`、`TASK_EVENT`、`TASK_DONE`），消费者按 Tag 过滤 Pop 时，队列拉取起点 `startOffset` 小于实际命中的消息偏移 `offset`；
   - 场景 B：单次 `Receive` 批量拉取多条消息（`maxMessageNum > 1`），返回列表中第 2 条及之后的消息满足 `offset > startOffset`。
3. **触发续租**：消费者在处理期间调用了 `SimpleConsumer.ChangeInvisibleDuration`（或开启 `AutoRenew=true` 触发 Proxy 内部 `ReceiptHandleProcessor` 自动续租）。

### 实测现场证据（UpSeek `CG_GO_VISUAL`）
- 单条视频任务（`UNIQ_KEY = 0100155DB3B56DF00B0B0B34AB00000015`）耗时约 `3m10s`，客户端设置 `invisibleDuration = 120s`、每 `20s` 调一次 `ChangeInvisibleDuration`。
- 初次 Pop（`T0 = 19:42:44`）生成的 `CK_0` 被第一次续租（`T1 = 19:43:04`）正常 Ack 销账；
- 从 `T1` 开始，后续每次续租（`19:43:04`、`19:43:25`、`19:43:45` ... 共 8 次）生成的 `CK_1 .. CK_8` 均未被后续续租或最终 `Ack` 匹配，到期后在 `%RETRY%CG_GO_VISUAL_UPSEEK_INGEST_TASK` 中产生了 8 条同 `UNIQ_KEY` 的重试消息（每条 `1ST_POP_TIME` 相差 `20~21s`，与续租周期严格吻合）。

---

## 2. 上游源码级根因定位

### 2.1 Broker 续租写入新 Checkpoint 的行为
`broker/src/main/java/org/apache/rocketmq/broker/processor/ChangeInvisibleTimeProcessor.java`（行 `166–180`、`257–359`）：

1. 收到 `ChangeInvisibleTime` 请求时，先调用 `appendCheckPointThenAckOrigin`：
   ```java
   PopCheckPoint ck = new PopCheckPoint();
   ck.setBitMap(0);
   ck.setNum((byte) 1);
   ck.setPopTime(popTime); // 新 popTime = now
   ck.setInvisibleTime(requestHeader.getInvisibleTime());
   ck.setStartOffset(offset); // <--- 注意：新 CK 的 startOffset 固定设为单条消息自身的 offset！
   ck.addDiff(0);
   ```
2. 随后 `ackOrigin` 读取客户端传入的**旧** `extraInfo`：
   ```java
   ackMsg.setAckOffset(requestHeader.getOffset());
   ackMsg.setStartOffset(ExtraInfoUtil.getCkQueueOffset(extraInfo)); // 旧 startOffset
   ackMsg.setPopTime(ExtraInfoUtil.getPopTime(extraInfo));           // 旧 popTime
   ```
   因此**第一次**续租时，`ackOrigin` 用旧 `startOffset`（如 `0`）成功消掉了初次 Pop 的 `CK_0`（`CK_0.startOffset == 0`）。
3. Broker 返回 `ChangeInvisibleTimeResponseHeader`，其中只包含 `popTime`、`invisibleTime`、`reviveQid`（不含 `startOffset`，因为协议约定新句柄的 `startOffset` 就是本次请求的 `requestHeader.getOffset()`）。

### 2.2 Cluster Mode vs Local Mode 的分叉（Bug 所在行）

- **Cluster Mode（正确实现）**——`client/src/main/java/org/apache/rocketmq/client/impl/MQClientAPIImpl.java` 行 `1025–1028`：
  ```java
  ackResult.setExtraInfo(ExtraInfoUtil
      .buildExtraInfo(requestHeader.getOffset(), responseHeader.getPopTime(), responseHeader.getInvisibleTime(),
          responseHeader.getReviveQid(), requestHeader.getTopic(), brokerName, requestHeader.getQueueId())
      + MessageConst.KEY_SEPARATOR + requestHeader.getOffset());
  ```
  首段 `ckQueueOffset`（即 `ReceiptHandle.startOffset`）明确填入了 **`requestHeader.getOffset()`**，与 `CK_1.startOffset` 完全一致。

- **Local Mode（缺陷实现）**——`proxy/src/main/java/org/apache/rocketmq/proxy/service/message/LocalMessageService.java` 行 `402–412`：
  ```java
  ackResult.setExtraInfo(ReceiptHandle.builder()
      .startOffset(handle.getStartOffset()) // <--- BUG：沿用了初次批量 Pop 的旧 startOffset（如 0）！
      .retrieveTime(responseHeader.getPopTime())
      .invisibleTime(responseHeader.getInvisibleTime())
      .reviveQueueId(responseHeader.getReviveQid())
      .topicType(handle.getTopicType())
      .brokerName(handle.getBrokerName())
      .queueId(handle.getQueueId())
      .offset(handle.getOffset())
      .build()
      .encode());
  ```

### 2.3 为什么对不上号会导致裂变
后续第 2 次续租（或最终 `Ack` / `BatchAck`）携带该返回句柄发往 Broker 时：
- 单条 `Ack`（`ChangeInvisibleTimeProcessor.ackOrigin` / `AckMessageProcessor.appendAck`）：构造的 `AckMsg.startOffset = 0`，而 Broker 侧 `CK_1.startOffset = 12`；`PopBufferMergeService` 与 `PopReviveService` 均按 `(topic, cid, queueId, startOffset, popTime, brokerName)` 索引匹配 Checkpoint，键不一致导致 `AckMsg` 落空。
- 批量 `BatchAck`（gRPC `AckMessageActivity` 默认走 `LocalMessageService.batchAckMessage` 行 `463, 471`）：构造 `BatchAck.startOffset = 0` 且 `bitSet.set(12 - 0)`，同样无法命中 `CK_1(startOffset = 12, num = 1, diff = [0])`。
- 最终 `CK_1 .. CK_N` 在各自 `popTime + invisibleTime` 到期后全部由 `PopReviveService` 复活投递进 `%RETRY%` 队列。

---

## 3. 上游 `apache/rocketmq` 修复方案（Issue `#11694` / PR `#11695`）

进一步核查 `LocalMessageService#changeInvisibleTime` 与调用方 `ConsumerProcessor#changeInvisibleTime` 时，确认同一处实现还伴随另外两项同源偏差：
1. **续租后 `commitLogOffset` 永久归零（10 段句柄污染）**：`ConsumerProcessor#changeInvisibleTime` 约定底层 `MessageService` 按 Cluster Mode 返回 **8 段** `extraInfo`，随后通过 `createHandle(ackResult.getExtraInfo(), commitLogOffset)` 拼接第 9 段 `commitLogOffset`；但 `LocalMessageService` 调用 `ReceiptHandle.builder()...build().encode()` 已自带默认第 9 段 `0`，二次拼接后变为 10 段，导致 `ReceiptHandle.decode` 固定读索引 8 永远得到 `0L`（影响后续 `ForwardMessageToDeadLetterQueue`）。
2. **非 `SUCCESS` 响应仍填充无效 `extraInfo`**：与 `MQClientAPIImpl` 只在 `ResponseCode.SUCCESS` 时设置 `popTime` 和 `extraInfo` 的契约不符。

### 最终修复（对齐 `MQClientAPIImpl#changeInvisibleTimeAsync`）

修改文件：`proxy/src/main/java/org/apache/rocketmq/proxy/service/message/LocalMessageService.java`

仅在 `ResponseCode.SUCCESS == r.getCode()` 时读取 `ChangeInvisibleTimeResponseHeader` 并用 `ExtraInfoUtil.buildExtraInfo(...)` 构造 8 段 `extraInfo`（`ckQueueOffset` 与 `msgQueueOffset` 均取 `requestHeader.getOffset()`），否则仅置 `AckStatus.NO_EXIST`：

```java
if (ResponseCode.SUCCESS == r.getCode()) {
    ChangeInvisibleTimeResponseHeader responseHeader = (ChangeInvisibleTimeResponseHeader) r.readCustomHeader();
    ackResult.setStatus(AckStatus.OK);
    ackResult.setPopTime(responseHeader.getPopTime());
    ackResult.setExtraInfo(ExtraInfoUtil.buildExtraInfo(
        requestHeader.getOffset(),
        responseHeader.getPopTime(),
        responseHeader.getInvisibleTime(),
        responseHeader.getReviveQid(),
        requestHeader.getTopic(),
        handle.getBrokerName(),
        requestHeader.getQueueId(),
        requestHeader.getOffset()));
} else {
    ackResult.setStatus(AckStatus.NO_EXIST);
}
```

### 边界兼容性核验（Broker 全部消费分支）
1. **默认非顺序 Pop（`popConsumerKVServiceEnable = false`, 非 Order）**：`ChangeInvisibleTimeProcessor:316` 写 `ck.setStartOffset(offset)`，`requestHeader.getOffset()` 精确匹配。
2. **顺序消费 Orderly Pop（`reviveQid == KeyBuilder.POP_ORDER_REVIVE_QUEUE == 999`）**：
   - 续租（`ChangeInvisibleTimeProcessor:184/227`）与单条 Ack（`AckMessageProcessor:216`）均只读取 `requestHeader.getOffset()`，不读 `extraInfo[0]`；
   - 批量 Ack（`LocalMessageService:468,476` + `AckMessageProcessor:251,256`）计算 `offset = startOffset + (queueOffset - startOffset) = queueOffset`，当 `startOffset = queueOffset` 时 `bitSet` 置第 `0` 位，还原出的 `offset` 仍精确等于 `queueOffset`。
3. **RocksDB KV Pop（`popConsumerKVServiceEnable = true`）与 Lite Topic Pop**：续租与 Ack 同样按真实 `offset` 定位记录，`startOffset = offset` 完全兼容。
4. **单元测试**（`proxy/src/test/java/org/apache/rocketmq/proxy/service/message/LocalMessageServiceTest.java`）：更新 `testChangeInvisibleTime` 并新增 `testChangeInvisibleTimeUpdatesStartOffsetToOffset`（`startOffset = 10L, offset = 12L`，含拼第 9 段 `commitLogOffset` 后的反向解码校验）与 `testChangeInvisibleTimeNotSuccess`（`ResponseCode.NO_MESSAGE`）。

---

## 4. UpSeek 落地方案与客户端纵深防护

- **服务端切换 Cluster Mode**：`deploy/docker-compose.yml` 拆分为独立 `rmqbroker` + `rmqproxy`，走上游无缺陷的 `ClusterMessageService`（`MQClientAPIImpl` 原生以 `offset` 构造续租后的 `ReceiptHandle`），客户端无需解析或修补私有句柄字符串。
- **客户端 `RenewMessageLease` 护栏**（`golang/internal/queue/queue.go`）：防护 `rocketmq-clients/golang/v5` `simple_consumer.go:121-123` 在服务端返回非 `OK` 状态或空句柄时将 `mv.ReceiptHandle` 覆盖为空串的隐患（自动回滚原句柄），并在 `runner.go` / `consumer.go` 中以 `sync.WaitGroup` 串行等待续租协程退出后再调用 `Ack`。

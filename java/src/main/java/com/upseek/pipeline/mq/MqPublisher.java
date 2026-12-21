package com.upseek.pipeline.mq;

import com.upseek.pipeline.mq.MqMessages.DoneMessage;
import com.upseek.pipeline.mq.MqMessages.EventMessage;
import com.upseek.pipeline.mq.MqMessages.WorkMessage;

public interface MqPublisher {

    void publishWork(WorkMessage msg);

    void publishEvent(EventMessage msg);

    void publishDone(DoneMessage msg);
}

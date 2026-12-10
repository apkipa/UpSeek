package com.upseek.dal.entity;

import com.baomidou.mybatisplus.annotation.IdType;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;
import java.time.Instant;

@TableName("video_item")
public class VideoItemEntity {

    @TableId(type = IdType.AUTO)
    private Long id;
    private Long creatorId;
    private String sourceKey;
    private String ingestMode;
    private Long createdBy;
    private String title;
    private String partTitle;
    private String description;
    private String tagsJson;
    private Integer durationSec;
    private Instant pubTime;
    private String sourceUrl;
    private String mediaStatus;
    private String ccStatus;
    private String asrStatus;
    private String spriteStatus;
    private String visualStatus;
    private String summaryStatus;
    private byte[] videoHash;
    private String videoKey;
    private String audioKey;
    private String coverKey;
    private String ccKey;
    private String asrKey;
    private String spriteKey;
    private String summaryKey;
    private Integer normVersion;
    private String visualModel;
    private Instant createdAt;
    private Instant updatedAt;

    public Long getId() { return id; }
    public void setId(Long id) { this.id = id; }
    public Long getCreatorId() { return creatorId; }
    public void setCreatorId(Long creatorId) { this.creatorId = creatorId; }
    public String getSourceKey() { return sourceKey; }
    public void setSourceKey(String sourceKey) { this.sourceKey = sourceKey; }
    public String getIngestMode() { return ingestMode; }
    public void setIngestMode(String ingestMode) { this.ingestMode = ingestMode; }
    public Long getCreatedBy() { return createdBy; }
    public void setCreatedBy(Long createdBy) { this.createdBy = createdBy; }
    public String getTitle() { return title; }
    public void setTitle(String title) { this.title = title; }
    public String getPartTitle() { return partTitle; }
    public void setPartTitle(String partTitle) { this.partTitle = partTitle; }
    public String getDescription() { return description; }
    public void setDescription(String description) { this.description = description; }
    public String getTagsJson() { return tagsJson; }
    public void setTagsJson(String tagsJson) { this.tagsJson = tagsJson; }
    public Integer getDurationSec() { return durationSec; }
    public void setDurationSec(Integer durationSec) { this.durationSec = durationSec; }
    public Instant getPubTime() { return pubTime; }
    public void setPubTime(Instant pubTime) { this.pubTime = pubTime; }
    public String getSourceUrl() { return sourceUrl; }
    public void setSourceUrl(String sourceUrl) { this.sourceUrl = sourceUrl; }
    public String getMediaStatus() { return mediaStatus; }
    public void setMediaStatus(String mediaStatus) { this.mediaStatus = mediaStatus; }
    public String getCcStatus() { return ccStatus; }
    public void setCcStatus(String ccStatus) { this.ccStatus = ccStatus; }
    public String getAsrStatus() { return asrStatus; }
    public void setAsrStatus(String asrStatus) { this.asrStatus = asrStatus; }
    public String getSpriteStatus() { return spriteStatus; }
    public void setSpriteStatus(String spriteStatus) { this.spriteStatus = spriteStatus; }
    public String getVisualStatus() { return visualStatus; }
    public void setVisualStatus(String visualStatus) { this.visualStatus = visualStatus; }
    public String getSummaryStatus() { return summaryStatus; }
    public void setSummaryStatus(String summaryStatus) { this.summaryStatus = summaryStatus; }
    public byte[] getVideoHash() { return videoHash; }
    public void setVideoHash(byte[] videoHash) { this.videoHash = videoHash; }
    public String getVideoKey() { return videoKey; }
    public void setVideoKey(String videoKey) { this.videoKey = videoKey; }
    public String getAudioKey() { return audioKey; }
    public void setAudioKey(String audioKey) { this.audioKey = audioKey; }
    public String getCoverKey() { return coverKey; }
    public void setCoverKey(String coverKey) { this.coverKey = coverKey; }
    public String getCcKey() { return ccKey; }
    public void setCcKey(String ccKey) { this.ccKey = ccKey; }
    public String getAsrKey() { return asrKey; }
    public void setAsrKey(String asrKey) { this.asrKey = asrKey; }
    public String getSpriteKey() { return spriteKey; }
    public void setSpriteKey(String spriteKey) { this.spriteKey = spriteKey; }
    public String getSummaryKey() { return summaryKey; }
    public void setSummaryKey(String summaryKey) { this.summaryKey = summaryKey; }
    public Integer getNormVersion() { return normVersion; }
    public void setNormVersion(Integer normVersion) { this.normVersion = normVersion; }
    public String getVisualModel() { return visualModel; }
    public void setVisualModel(String visualModel) { this.visualModel = visualModel; }
    public Instant getCreatedAt() { return createdAt; }
    public void setCreatedAt(Instant createdAt) { this.createdAt = createdAt; }
    public Instant getUpdatedAt() { return updatedAt; }
    public void setUpdatedAt(Instant updatedAt) { this.updatedAt = updatedAt; }
}

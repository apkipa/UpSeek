package com.upseek.dal.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.upseek.dal.entity.VideoItemEntity;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;

@Mapper
public interface VideoItemMapper extends BaseMapper<VideoItemEntity> {

    @Select("SELECT * FROM video_item WHERE id = #{id} FOR UPDATE")
    VideoItemEntity selectByIdForUpdate(@Param("id") long id);

    @Select("SELECT * FROM video_item WHERE video_hash = #{videoHash} LIMIT 1")
    VideoItemEntity findByVideoHash(@Param("videoHash") byte[] videoHash);

    @Select("SELECT id FROM video_item WHERE video_key = #{videoKey} LIMIT 1")
    Long findIdByVideoKey(@Param("videoKey") String videoKey);

    @Select("SELECT id FROM video_item WHERE creator_id = #{creatorId} AND source_key = #{sourceKey} LIMIT 1")
    Long findIdByCreatorSource(@Param("creatorId") long creatorId, @Param("sourceKey") String sourceKey);
}

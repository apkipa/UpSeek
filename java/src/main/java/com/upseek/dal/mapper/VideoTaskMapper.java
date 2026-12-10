package com.upseek.dal.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.upseek.dal.entity.VideoTaskEntity;
import java.util.List;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;

@Mapper
public interface VideoTaskMapper extends BaseMapper<VideoTaskEntity> {

    @Select("SELECT * FROM video_task WHERE id = #{id} FOR UPDATE")
    VideoTaskEntity selectByIdForUpdate(@Param("id") long id);

    @Select("SELECT * FROM video_task WHERE group_id = #{groupId} ORDER BY id ASC FOR UPDATE")
    List<VideoTaskEntity> selectGroupForUpdate(@Param("groupId") long groupId);

    @Select("SELECT * FROM video_task WHERE group_id = #{groupId} ORDER BY id ASC")
    List<VideoTaskEntity> selectByGroupId(@Param("groupId") long groupId);
}

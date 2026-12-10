package com.upseek.dal.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.upseek.dal.entity.CreatorEntity;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;
import org.apache.ibatis.annotations.Update;

@Mapper
public interface CreatorMapper extends BaseMapper<CreatorEntity> {

    @Select("SELECT * FROM creator WHERE platform = #{platform} AND platform_uid = #{platformUid} LIMIT 1")
    CreatorEntity findByPlatformUid(@Param("platform") String platform, @Param("platformUid") String platformUid);

    @Select("SELECT * FROM creator WHERE id = #{id} FOR UPDATE")
    CreatorEntity selectByIdForUpdate(@Param("id") long id);

    @Update("UPDATE creator SET avatar_key = #{avatarKey} WHERE id = #{id}")
    int updateAvatarKey(@Param("id") long id, @Param("avatarKey") String avatarKey);
}

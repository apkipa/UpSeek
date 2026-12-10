package com.upseek.dal.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.upseek.dal.entity.SysUserEntity;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;

@Mapper
public interface SysUserMapper extends BaseMapper<SysUserEntity> {

    @Select("SELECT * FROM sys_user WHERE username = #{username} LIMIT 1")
    SysUserEntity findByUsername(@Param("username") String username);

    @Select("SELECT COUNT(*) FROM sys_user WHERE role = 'ADMIN' AND status = 'ACTIVE' FOR UPDATE")
    long countActiveAdmins();

    @Select("SELECT * FROM sys_user WHERE id = #{id} FOR UPDATE")
    SysUserEntity selectByIdForUpdate(@Param("id") long id);
}

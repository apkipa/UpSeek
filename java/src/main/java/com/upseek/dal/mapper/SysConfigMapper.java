package com.upseek.dal.mapper;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.upseek.dal.entity.SysConfigEntity;
import org.apache.ibatis.annotations.Insert;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;

@Mapper
public interface SysConfigMapper extends BaseMapper<SysConfigEntity> {

    @Insert("""
            INSERT INTO sys_config (cfg_key, cfg_value)
            VALUES (#{cfgKey}, CAST(#{cfgValue} AS JSON))
            ON DUPLICATE KEY UPDATE cfg_value = VALUES(cfg_value), updated_at = NOW(3)
            """)
    int upsert(@Param("cfgKey") String cfgKey, @Param("cfgValue") String cfgValue);

    @Insert("""
            INSERT IGNORE INTO sys_config (cfg_key, cfg_value)
            VALUES (#{cfgKey}, CAST(#{cfgValue} AS JSON))
            """)
    int insertIgnore(@Param("cfgKey") String cfgKey, @Param("cfgValue") String cfgValue);
}

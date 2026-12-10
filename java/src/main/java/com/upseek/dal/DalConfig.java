package com.upseek.dal;

import org.mybatis.spring.annotation.MapperScan;
import org.springframework.context.annotation.Configuration;

@Configuration
@MapperScan("com.upseek.dal.mapper")
public class DalConfig {}

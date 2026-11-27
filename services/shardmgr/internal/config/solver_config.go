package config

import (
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/common"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/smgjson"
)

type SolverConfig struct {
	SoftSolverConfig     BaseSolverConfig
	AssignSolverConfig   BaseSolverConfig
	UnassignSolverConfig BaseSolverConfig
}

func NewSolverConfig() *SolverConfig {
	return &SolverConfig{
		SoftSolverConfig:     NewBaseSolverConfig(),
		AssignSolverConfig:   NewBaseSolverConfig(),
		UnassignSolverConfig: NewBaseSolverConfig(),
	}
}

type BaseSolverConfig struct {
	SolverEnabled bool
	RunPerMinute  int
	ExplorePerRun int
}

func NewBaseSolverConfig() BaseSolverConfig {
	return BaseSolverConfig{
		SolverEnabled: true,
		RunPerMinute:  10,
		ExplorePerRun: 10,
	}
}

func (bsc *BaseSolverConfig) ToJson() *smgjson.BaseSolverConfigJson {
	cfg := &smgjson.BaseSolverConfigJson{
		SolverEnabled: nil,
		RunPerMinute:  nil,
		ExplorePerRun: nil,
	}
	val := common.Int8FromBool(bsc.SolverEnabled)
	cfg.SolverEnabled = &val
	if bsc.RunPerMinute > 0 {
		intVal := int32(bsc.RunPerMinute)
		cfg.RunPerMinute = &intVal
	}
	if bsc.ExplorePerRun > 0 {
		intVal := int32(bsc.ExplorePerRun)
		cfg.ExplorePerRun = &intVal
	}
	return cfg
}

// type SoftSolverConfig struct {
// 	BaseSolverConfig
// }

// type AssignSolverConfig struct {
// 	BaseSolverConfig
// }

// type UnassignSolverConfig struct {
// 	BaseSolverConfig
// }

func SolverConfigJsonToConfig(sjc *smgjson.SolverConfigJson) SolverConfig {
	if sjc == nil {
		return SolverConfig{
			SoftSolverConfig:     NewBaseSolverConfig(),
			AssignSolverConfig:   NewBaseSolverConfig(),
			UnassignSolverConfig: NewBaseSolverConfig(),
		}
	}
	cfg := SolverConfig{
		SoftSolverConfig:     BaseSolverConfigFromJson(sjc.SoftSolverConfig),
		AssignSolverConfig:   BaseSolverConfigFromJson(sjc.AssignSolverConfig),
		UnassignSolverConfig: BaseSolverConfigFromJson(sjc.UnassignSolverConfig),
	}
	return cfg
}

func (sc *SolverConfig) ToJsonObj() *smgjson.SolverConfigJson {
	cfg := &smgjson.SolverConfigJson{
		SoftSolverConfig:     sc.SoftSolverConfig.ToJson(),
		AssignSolverConfig:   sc.AssignSolverConfig.ToJson(),
		UnassignSolverConfig: sc.UnassignSolverConfig.ToJson(),
	}
	return cfg
}

func BaseSolverConfigFromJson(ssc *smgjson.BaseSolverConfigJson) BaseSolverConfig {
	// 未写的字段取 NewBaseSolverConfig 的默认值，与整段 solver_config 缺失时一致。
	// 此前这里 SolverEnabled 初值为 false：只写了一个子段来调参，另外两个 solver 就被静默禁用。
	cfg := NewBaseSolverConfig()
	if ssc == nil {
		return cfg
	}
	if ssc.SolverEnabled != nil {
		cfg.SolverEnabled = common.BoolFromInt8(*ssc.SolverEnabled)
	}
	if ssc.RunPerMinute != nil {
		cfg.RunPerMinute = int(*ssc.RunPerMinute)
	}
	if ssc.ExplorePerRun != nil {
		cfg.ExplorePerRun = int(*ssc.ExplorePerRun)
	}
	return cfg
}

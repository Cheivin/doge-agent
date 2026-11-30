package harness

// Identity 描述宿主产品身份：默认系统提示词中的产品名、工具子进程环境变量前缀。
// 零值表示中性文案、不注入环境变量——库不假设自己叫哪个名字。
type Identity struct {
	Name      string // 产品名（如 "doge"）；空 = 中性文案
	EnvPrefix string // 环境变量前缀（如 "DOGE"）；空 = 不注入
}

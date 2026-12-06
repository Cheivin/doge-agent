// pattern.go 内联的 glob 匹配（原 lib/internal/pattern，零依赖）：mcp 拆为
// 独立模块后无法再引用其他模块的 internal 包，这里保留一份私有实现。
package mcp

// matchGlob 报告 glob 模式是否匹配 s：`*` 匹配任意序列（含斜杠与空格），
// `?` 匹配单个字符。
func matchGlob(pattern, s string) bool {
	return matchGlobAt(pattern, s, 0, 0)
}

func matchGlobAt(p, s string, pIdx, si int) bool {
	for pIdx < len(p) {
		switch p[pIdx] {
		case '*':
			// Collapse consecutive stars, then try consuming 0..n runes.
			for pIdx < len(p) && p[pIdx] == '*' {
				pIdx++
			}
			if pIdx == len(p) {
				return true
			}
			for i := si; i <= len(s); i++ {
				if matchGlobAt(p, s, pIdx, i) {
					return true
				}
			}
			return false
		case '?':
			if si >= len(s) {
				return false
			}
			pIdx++
			si++
		default:
			if si >= len(s) || p[pIdx] != s[si] {
				return false
			}
			pIdx++
			si++
		}
	}
	return si == len(s)
}

package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/RealAlexandreAI/json-repair"
)

// toolNameRe 从坏 JSON 原文里提取可辨认的工具名。
var toolNameRe = regexp.MustCompile(`"name"\s*:\s*"([^"]+)"`)

// salvageToolNamesFromRaw 从无法解析的工具 JSON 原文里提取可辨认的工具名。
// 仅当恰好出现一个名字时才可兜底：多个名字意味着多调用数组，
// 无法为每一项划定原文边界。
func salvageToolNamesFromRaw(raw string) ([]TaggedToolCall, bool) {
	matches := toolNameRe.FindAllStringSubmatch(raw, 2)
	if len(matches) != 1 {
		return nil, false
	}
	name := strings.TrimSpace(matches[0][1])
	if name == "" {
		return nil, false
	}
	return []TaggedToolCall{{
		Name:      name,
		Arguments: map[string]any{"raw": raw},
	}}, true
}

// 上游模型偶尔在工具调用 JSON 里产出语法损伤（线上观测：字符串值丢失开头引号）。
// 修复分两级：
//  1. 解析器错误引导的定点修复——只依据 encoding/json 的 SyntaxError 做局部补丁
//     （缺失引号、裸控制字符、尾逗号），语义零损伤；
//  2. json_repair 库兜底——覆盖单引号、python 字面量、截断补全等形态，
//     但整体重写有语义损伤风险，残余错误由客户端的 schema 校验兜住（is_error 回喂）。
const repairIterationLimit = 3

// unmarshalToolCallJSON 严格解析失败时按「定点修复→库兜底」尝试修复后再解析。
// 修复彻底失败时返回原始解析错误，信息更贴近病因。
func unmarshalToolCallJSON(raw string) (any, error) {
	var payload any
	err := json.Unmarshal([]byte(raw), &payload)
	if err == nil {
		return payload, nil
	}
	repaired, rerr := repairToolCallJSON(raw)
	if rerr != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(repaired), &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// repairToolCallJSON 把坏 JSON 修复为合法 JSON 文本。
func repairToolCallJSON(raw string) (string, error) {
	if fixed, ok := repairByParseErrors(raw); ok {
		return fixed, nil
	}
	fixed, err := jsonrepair.RepairJSON(raw)
	if err != nil {
		return "", fmt.Errorf("json repair failed: %w", err)
	}
	return fixed, nil
}

// repairByParseErrors 依据解析器的 SyntaxError 反复定点修补，直到能通过严格解析。
// 任何一轮遇到无法定点处理的错误即放弃（交由库兜底）。
func repairByParseErrors(raw string) (string, bool) {
	current := raw
	for range repairIterationLimit {
		var payload any
		err := json.Unmarshal([]byte(current), &payload)
		if err == nil {
			return current, true
		}
		var serr *json.SyntaxError
		if !errors.As(err, &serr) {
			return "", false
		}
		fixed, ok := applyMinimalFix(current, serr)
		if !ok {
			return "", false
		}
		current = fixed
	}
	return "", false
}

// applyMinimalFix 依据一条 SyntaxError 对文本做一处局部修补。
func applyMinimalFix(s string, serr *json.SyntaxError) (string, bool) {
	msg := serr.Error()
	off := int(serr.Offset)
	charAt := func(i int) (byte, bool) {
		if i < 0 || i >= len(s) {
			return 0, false
		}
		return s[i], true
	}

	// 字符串内出现裸控制字符（未转义换行等）：原地转义。
	if strings.Contains(msg, "in string") {
		for _, i := range []int{off - 1, off - 2} {
			b, ok := charAt(i)
			if !ok || b >= 0x20 {
				continue
			}
			esc := map[byte]string{'\n': `\n`, '\r': `\r`, '\t': `\t`}[b]
			if esc == "" {
				esc = fmt.Sprintf(`\u%04x`, b)
			}
			return s[:i] + esc + s[i+1:], true
		}
		return "", false
	}

	if !strings.Contains(msg, "looking for beginning of value") &&
		!strings.Contains(msg, "looking for beginning of object key string") {
		return "", false
	}

	// Go 的 Offset 指向已读字节数，出错字符位于 off-1。
	b, ok := charAt(off - 1)
	if !ok {
		return "", false
	}
	if b == ']' || b == '}' {
		// 尾逗号：删去结构闭合符前最后一个逗号。
		for i := off - 2; i >= 0; i-- {
			c := s[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				continue
			}
			if c == ',' {
				return s[:i] + s[i+1:], true
			}
			return "", false
		}
		return "", false
	}
	if isJSONValueStarter(b) {
		// 数字、字面量（true/false/null 的起首）或结构符：交给库兜底。
		return "", false
	}
	// 其余一律按「值或键缺失开头引号」处理。插入点看结构符与出错字符之间的空白：
	// 单个空白按 JSON 分隔符跳过（引号紧贴出错字符）；多个空白视为值的一部分
	// （线上样本里是 Rust 代码缩进），引号插在冒号/逗号之后把空白保进值里。
	ins := off - 1
	k := off - 2
	for k >= 0 && isSpace(s[k]) {
		k--
	}
	if k >= 0 && (s[k] == ':' || s[k] == ',') && (off-1)-k > 2 {
		ins = k + 1
	}
	return s[:ins] + `"` + s[ins:], true
}

// isJSONValueStarter 判断字符是否可能是合法 JSON 值的起首
// （数字、true/false/null 字面量、结构符）。这类位置缺的未必是引号。
func isJSONValueStarter(b byte) bool {
	switch {
	case b >= '0' && b <= '9', b == '-', b == '+':
		return true
	case b == 't' || b == 'T' || b == 'f' || b == 'F' || b == 'n' || b == 'N':
		return true
	case b == '{' || b == '}' || b == '[' || b == ']' || b == ',' || b == '"':
		return true
	}
	return false
}

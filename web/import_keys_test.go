package web

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"unicode"
)

// importKeySeparatorsSource 取出 app.js 里 IMPORT_KEY_SEPARATORS 字符类的源码。
func importKeySeparatorsSource(t *testing.T) string {
	t.Helper()
	raw, err := FS.ReadFile("app.js")
	if err != nil {
		t.Fatalf("读取 app.js: %v", err)
	}
	re := regexp.MustCompile(`IMPORT_KEY_SEPARATORS = /\[([^]]+)\]`)
	m := re.FindSubmatch(raw)
	if m == nil {
		t.Fatal("app.js 里找不到 IMPORT_KEY_SEPARATORS 字符类")
	}
	return string(m[1])
}

// unescapeClass 把字符类源码展开成码点集合（支持 \t\n\v\f\r、\uXXXX 与 a-b 范围）。
func unescapeClass(t *testing.T, class string) map[rune]bool {
	t.Helper()
	set := map[rune]bool{}
	runes := []rune(class)
	add := func(r rune) { set[r] = true }
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '\\':
			i++
			if i >= len(runes) {
				t.Fatal("字符类以反斜杠结尾")
			}
			var r rune
			switch runes[i] {
			case 't':
				r = '\t'
			case 'n':
				r = '\n'
			case 'v':
				r = '\v'
			case 'f':
				r = '\f'
			case 'r':
				r = '\r'
			case 'u':
				if i+4 >= len(runes) {
					t.Fatalf("\\u 转义不完整: %q", class)
				}
				v, err := strconv.ParseUint(string(runes[i+1:i+5]), 16, 32)
				if err != nil {
					t.Fatalf("\\uXXXX 解析失败: %v", err)
				}
				r = rune(v)
				i += 4
			default:
				t.Fatalf("未支持的转义 \\%c", runes[i])
			}
			// 范围 a-b：b 可能还是转义。
			if i+2 < len(runes) && runes[i+1] == '-' {
				lo := r
				i += 2
				if runes[i] == '\\' {
					i++
					if runes[i] == 'u' {
						v, err := strconv.ParseUint(string(runes[i+1:i+5]), 16, 32)
						if err != nil {
							t.Fatalf("\\uXXXX 解析失败: %v", err)
						}
						r = rune(v)
						i += 4
					} else {
						t.Fatalf("范围端点不支持转义 \\%c", runes[i])
					}
				} else {
					r = runes[i]
				}
				for c := lo; c <= r; c++ {
					add(c)
				}
				continue
			}
			add(r)
		default:
			add(runes[i])
		}
	}
	return set
}

// TestImportKeySeparatorsMatchGo 钉住前后端切分契约：app.js 的 IMPORT_KEY_SEPARATORS
// 必须与后端 strings.Fields 的空白集合（unicode.IsSpace）逐码点等价——不等价时
// SSE 的 index 会错位，失败的 key 会被回填成别的 key。
func TestImportKeySeparatorsMatchGo(t *testing.T) {
	set := unescapeClass(t, importKeySeparatorsSource(t))
	for r := rune(0); r <= 0x10FFFF; r++ {
		if unicode.IsSpace(r) != set[r] {
			if unicode.IsSpace(r) {
				panic := fmt.Sprintf("U+%04X 是 Go 空白但前端字符类没有", r)
				t.Fatal(panic)
			}
			t.Fatalf("U+%04X 不是 Go 空白但前端字符类包含", r)
		}
	}
}

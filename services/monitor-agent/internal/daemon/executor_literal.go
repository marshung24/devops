package daemon

// script 輸出的型別字面（D01-IF07）：先去掉 stdout 尾端全部 \n 與 \r，再依宣告型別驗證並取記錄值。
// 只驗文法、不轉型；number 保留原字面，text、json 保留原文。

import (
	"bytes"
	"encoding/json"
	"regexp"
	"unicode/utf8"
)

// numberLiteral 是 RFC 8259 number 文法：十進位、可帶小數與指數，無前置 +、無 NaN／Inf／十六進位
var numberLiteral = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// asciiSpace 是 bool、number 去前後空白時的 ASCII 空白字元
const asciiSpace = " \t\n\v\f\r"

// scriptLiteral 依宣告型別 bool、number、text、json 驗證 stdout；合格回記錄值與 true，否則回 false
func scriptLiteral(valueType string, stdout []byte) (string, bool) {
	b := bytes.TrimRight(stdout, "\r\n")
	switch valueType {
	case "bool":
		switch string(bytes.Trim(b, asciiSpace)) {
		case "1", "true":
			return "true", true
		case "0", "false":
			return "false", true
		}
	case "number":
		if t := bytes.Trim(b, asciiSpace); numberLiteral.Match(t) {
			return string(t), true
		}
	case "text":
		if utf8.Valid(b) {
			return string(b), true
		}
	case "json":
		// json.Valid 不拒非法 UTF-8，RFC 8259 要求 UTF-8，另行檢查
		if utf8.Valid(b) && json.Valid(b) {
			return string(b), true
		}
	}
	return "", false
}

package formulacalc

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/bytedance/sonic"
	"github.com/shopspring/decimal"
)

type Rule struct {
	Condition string             `json:"condition"`  // 条件表达式，使用占位符 ${变量名}
	Formula   string             `json:"formula"`    // 计算公式，使用占位符 ${变量名}
	MaxPoints int64              `json:"max_points"` // 最大点数（>0 时生效）
	Variables map[string]float64 `json:"variables"`  // 规则内变量（可为小数），优先级高于 Paths
}

type CostFormula struct {
	Paths map[string]string `json:"paths"` // 占位符到 JSON 路径的映射
	Rules []Rule            `json:"rules"` // 计算规则数组
}

var placeholderRe = regexp.MustCompile(`\$\{([a-zA-Z0-9_]+)\}`)
var allowedExprCharsetRe = regexp.MustCompile(`^[0-9A-Za-z_\s+\-*/().<>=!&|]+$`)

// normalizeExpr 将 "${var}" 转为变量名 "var"。
func normalizeExpr(expr string) string {
	return placeholderRe.ReplaceAllString(expr, `${1}`)
}

// buildParams 根据 Paths 和 rule.Variables 组装表达式参数，Variables 覆盖同名 Path。
func buildParams(decodedData any, paths map[string]string, rule Rule) (map[string]any, error) {
	toDec := func(v any) (decimal.Decimal, bool) {
		switch x := v.(type) {
		case decimal.Decimal:
			return x, true
		case string:
			d, err := decimal.NewFromString(x)
			return d, err == nil
		case json.Number:
			d, err := decimal.NewFromString(x.String())
			return d, err == nil
		case float64:
			return decimal.NewFromFloat(x), true
		case float32:
			return decimal.NewFromFloat32(x), true
		}
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return decimal.NewFromInt(rv.Int()), true
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			u := rv.Uint()
			if u > uint64(math.MaxInt64) {
				return decimal.Decimal{}, false
			}
			return decimal.NewFromInt(int64(u)), true
		case reflect.Float32, reflect.Float64:
			return decimal.NewFromFloat(rv.Float()), true
		default:
			return decimal.Decimal{}, false
		}
	}

	lookup := func(path string) (any, bool) {
		cur := decodedData
		for _, p := range strings.Split(path, ".") {
			if p == "" {
				return nil, false
			}
			switch node := cur.(type) {
			case map[string]any:
				v, ok := node[p]
				if !ok {
					return nil, false
				}
				cur = v
			case []any:
				idx, err := strconv.Atoi(p)
				if err != nil || idx < 0 || idx >= len(node) {
					return nil, false
				}
				cur = node[idx]
			default:
				return nil, false
			}
		}
		return cur, true
	}

	params := make(map[string]any, len(paths)+len(rule.Variables))
	for name, path := range paths {
		if name == "" || path == "" {
			continue
		}
		raw, ok := lookup(path)
		if !ok {
			return nil, fmt.Errorf("path not found: %s -> %s", name, path)
		}
		d, ok := toDec(raw)
		if !ok {
			return nil, fmt.Errorf("path value is not a number: %s -> %s (type=%T)", name, path, raw)
		}
		params[name] = d
	}
	for k, v := range rule.Variables {
		if k != "" {
			params[k] = decimal.NewFromFloat(v)
		}
	}
	return params, nil
}

type value struct {
	num    decimal.Decimal
	b      bool
	isBool bool
}

type tokenKind uint8

const (
	tokEOF tokenKind = iota
	tokNumber
	tokIdent
	tokBool
	tokLParen
	tokRParen
	tokPlus
	tokMinus
	tokStar
	tokSlash
	tokLT
	tokLTE
	tokGT
	tokGTE
	tokEQ
	tokNEQ
	tokAnd
	tokOr
	tokNot
)

type token struct {
	kind tokenKind
	pos  int
	text string
	dec  decimal.Decimal
	b    bool
}

type lexer struct {
	s   string
	i   int
	cur token
}

// skipSpace 跳过当前起的所有空白字符。
func (l *lexer) skipSpace() {
	for l.i < len(l.s) {
		b := l.s[l.i]
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			return
		}
		l.i++
	}
}

// next 读取下一个 token 到 l.cur，跳过前导空白。
func (l *lexer) next() error {
	l.skipSpace()
	start := l.i
	if l.i >= len(l.s) {
		l.cur = token{kind: tokEOF, pos: l.i}
		return nil
	}

	if l.i+1 < len(l.s) {
		switch l.s[l.i : l.i+2] {
		case "&&":
			l.cur = token{kind: tokAnd, pos: start, text: "&&"}
			l.i += 2
			return nil
		case "||":
			l.cur = token{kind: tokOr, pos: start, text: "||"}
			l.i += 2
			return nil
		case "<=":
			l.cur = token{kind: tokLTE, pos: start, text: "<="}
			l.i += 2
			return nil
		case ">=":
			l.cur = token{kind: tokGTE, pos: start, text: ">="}
			l.i += 2
			return nil
		case "==":
			l.cur = token{kind: tokEQ, pos: start, text: "=="}
			l.i += 2
			return nil
		case "!=":
			l.cur = token{kind: tokNEQ, pos: start, text: "!="}
			l.i += 2
			return nil
		}
	}

	switch l.s[l.i] {
	case '(':
		l.cur = token{kind: tokLParen, pos: start, text: "("}
		l.i++
		return nil
	case ')':
		l.cur = token{kind: tokRParen, pos: start, text: ")"}
		l.i++
		return nil
	case '+':
		l.cur = token{kind: tokPlus, pos: start, text: "+"}
		l.i++
		return nil
	case '-':
		l.cur = token{kind: tokMinus, pos: start, text: "-"}
		l.i++
		return nil
	case '*':
		l.cur = token{kind: tokStar, pos: start, text: "*"}
		l.i++
		return nil
	case '/':
		l.cur = token{kind: tokSlash, pos: start, text: "/"}
		l.i++
		return nil
	case '<':
		l.cur = token{kind: tokLT, pos: start, text: "<"}
		l.i++
		return nil
	case '>':
		l.cur = token{kind: tokGT, pos: start, text: ">"}
		l.i++
		return nil
	case '!':
		l.cur = token{kind: tokNot, pos: start, text: "!"}
		l.i++
		return nil
	}

	if (l.s[l.i] >= '0' && l.s[l.i] <= '9') || l.s[l.i] == '.' {
		j := l.i
		dot := false
		for j < len(l.s) {
			c := l.s[j]
			if c == '.' {
				if dot {
					break
				}
				dot = true
				j++
				continue
			}
			if c < '0' || c > '9' {
				break
			}
			j++
		}
		txt := l.s[l.i:j]
		if txt == "." {
			return fmt.Errorf("invalid number at pos %d: %q", start, txt)
		}
		if strings.HasPrefix(txt, ".") {
			txt = "0" + txt
		}
		if strings.HasSuffix(txt, ".") {
			txt = txt + "0"
		}
		d, err := decimal.NewFromString(txt)
		if err != nil {
			return fmt.Errorf("invalid number at pos %d: %q", start, txt)
		}
		l.cur = token{kind: tokNumber, pos: start, text: txt, dec: d}
		l.i = j
		return nil
	}

	if (l.s[l.i] >= 'a' && l.s[l.i] <= 'z') || (l.s[l.i] >= 'A' && l.s[l.i] <= 'Z') || l.s[l.i] == '_' {
		j := l.i + 1
		for j < len(l.s) {
			c := l.s[j]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				break
			}
			j++
		}
		txt := l.s[l.i:j]
		if txt == "true" || txt == "false" {
			l.cur = token{kind: tokBool, pos: start, text: txt, b: (txt == "true")}
		} else {
			l.cur = token{kind: tokIdent, pos: start, text: txt}
		}
		l.i = j
		return nil
	}

	return fmt.Errorf("unexpected character at pos %d: %q", start, l.s[l.i:l.i+1])
}

type parser struct {
	l      *lexer
	params map[string]any
}

// parse 解析完整表达式并返回求值结果，要求消费到 EOF。
func (p *parser) parse() (value, error) {
	v, err := p.parseExpr(1)
	if err != nil {
		return value{}, err
	}
	if p.l.cur.kind != tokEOF {
		return value{}, fmt.Errorf("unexpected token %q at pos %d", p.l.cur.text, p.l.cur.pos)
	}
	return v, nil
}

// parseExpr 以 minPrec 为下限解析并立即求值（优先级爬升/Pratt）。
func (p *parser) parseExpr(minPrec int) (value, error) {
	var left value
	switch p.l.cur.kind {
	case tokNot, tokPlus, tokMinus:
		op := p.l.cur.kind
		if err := p.l.next(); err != nil {
			return value{}, err
		}
		rhs, err := p.parseExpr(7)
		if err != nil {
			return value{}, err
		}
		switch op {
		case tokNot:
			if !rhs.isBool {
				return value{}, fmt.Errorf("expected bool, got number")
			}
			left = value{b: !rhs.b, isBool: true}
		case tokPlus:
			if rhs.isBool {
				return value{}, fmt.Errorf("expected number, got bool")
			}
			left = rhs
		default: // tokMinus
			if rhs.isBool {
				return value{}, fmt.Errorf("expected number, got bool")
			}
			left = value{num: rhs.num.Neg()}
		}
	default:
		v, err := p.parsePrimary()
		if err != nil {
			return value{}, err
		}
		left = v
	}

	for {
		op := p.l.cur.kind
		prec := 0
		switch op {
		case tokOr:
			prec = 1
		case tokAnd:
			prec = 2
		case tokEQ, tokNEQ:
			prec = 3
		case tokLT, tokLTE, tokGT, tokGTE:
			prec = 4
		case tokPlus, tokMinus:
			prec = 5
		case tokStar, tokSlash:
			prec = 6
		}
		if prec < minPrec {
			break
		}
		if err := p.l.next(); err != nil {
			return value{}, err
		}
		right, err := p.parseExpr(prec + 1)
		if err != nil {
			return value{}, err
		}
		switch op {
		case tokPlus, tokMinus, tokStar, tokSlash:
			if left.isBool || right.isBool {
				return value{}, fmt.Errorf("expected number, got bool")
			}
			switch op {
			case tokPlus:
				left = value{num: left.num.Add(right.num)}
			case tokMinus:
				left = value{num: left.num.Sub(right.num)}
			case tokStar:
				left = value{num: left.num.Mul(right.num)}
			default:
				left = value{num: left.num.Div(right.num)}
			}
		case tokLT, tokLTE, tokGT, tokGTE:
			if left.isBool || right.isBool {
				return value{}, fmt.Errorf("expected number, got bool")
			}
			cmp := left.num.Cmp(right.num)
			switch op {
			case tokLT:
				left = value{b: cmp < 0, isBool: true}
			case tokLTE:
				left = value{b: cmp <= 0, isBool: true}
			case tokGT:
				left = value{b: cmp > 0, isBool: true}
			default:
				left = value{b: cmp >= 0, isBool: true}
			}
		case tokAnd, tokOr:
			if !left.isBool || !right.isBool {
				return value{}, fmt.Errorf("expected bool, got number")
			}
			if op == tokAnd {
				left = value{b: left.b && right.b, isBool: true}
			} else {
				left = value{b: left.b || right.b, isBool: true}
			}
		default: // tokEQ, tokNEQ
			if left.isBool != right.isBool {
				return value{}, fmt.Errorf("cannot compare bool with number")
			}
			eq := false
			if left.isBool {
				eq = left.b == right.b
			} else {
				eq = left.num.Equal(right.num)
			}
			if op == tokNEQ {
				eq = !eq
			}
			left = value{b: eq, isBool: true}
		}
	}
	return left, nil
}

// parsePrimary 解析数字、布尔、标识符或括号表达式。
func (p *parser) parsePrimary() (value, error) {
	switch p.l.cur.kind {
	case tokNumber:
		d := p.l.cur.dec
		if err := p.l.next(); err != nil {
			return value{}, err
		}
		return value{num: d}, nil
	case tokBool:
		b := p.l.cur.b
		if err := p.l.next(); err != nil {
			return value{}, err
		}
		return value{b: b, isBool: true}, nil
	case tokIdent:
		name := p.l.cur.text
		if err := p.l.next(); err != nil {
			return value{}, err
		}
		raw, ok := p.params[name]
		if !ok {
			return value{}, fmt.Errorf("unknown identifier %q", name)
		}
		d, ok := raw.(decimal.Decimal)
		if !ok {
			return value{}, fmt.Errorf("identifier %q is not a number (type=%T)", name, raw)
		}
		return value{num: d}, nil
	case tokLParen:
		if err := p.l.next(); err != nil {
			return value{}, err
		}
		v, err := p.parseExpr(1)
		if err != nil {
			return value{}, err
		}
		if p.l.cur.kind != tokRParen {
			return value{}, fmt.Errorf("expected ')' at pos %d", p.l.cur.pos)
		}
		if err := p.l.next(); err != nil {
			return value{}, err
		}
		return v, nil
	default:
		return value{}, fmt.Errorf("unexpected token %q at pos %d", p.l.cur.text, p.l.cur.pos)
	}
}

// evalValue 校验并解析表达式，返回求值结果 value。
func evalValue(expr string, params map[string]any) (value, error) {
	if expr == "" {
		return value{}, errors.New("empty expression")
	}
	if !allowedExprCharsetRe.MatchString(expr) {
		return value{}, fmt.Errorf("expression contains illegal characters: %q", expr)
	}
	l := &lexer{s: expr}
	if err := l.next(); err != nil {
		return value{}, err
	}
	p := &parser{l: l, params: params}
	return p.parse()
}

// CalculateCost 按 costFormula 的 Paths/Rules 从 data 中取数并匹配规则计算成本，结果限制在 [0,max_points] 并向上取整。
func CalculateCost(data any, costFormula CostFormula) (int64, error) {
	if len(costFormula.Rules) == 0 {
		return 0, errors.New("no rules in costFormula")
	}

	dataJSON, err := sonic.Marshal(data)
	if err != nil {
		return 0, fmt.Errorf("marshal data failed: %w", err)
	}
	var decoded any
	if err := sonic.Unmarshal(dataJSON, &decoded); err != nil {
		return 0, fmt.Errorf("unmarshal data failed: %w", err)
	}

	for i, rule := range costFormula.Rules {
		params, err := buildParams(decoded, costFormula.Paths, rule)
		if err != nil {
			return 0, fmt.Errorf("build params for rule[%d] failed: %w", i, err)
		}

		cond := normalizeExpr(rule.Condition)
		cv, err := evalValue(cond, params)
		if err != nil {
			return 0, fmt.Errorf("evaluate condition for rule[%d] failed (expr=%q): %w", i, cond, err)
		}
		if !cv.isBool {
			return 0, fmt.Errorf("evaluate condition for rule[%d] failed (expr=%q): condition did not evaluate to bool", i, cond)
		}
		if !cv.b {
			continue
		}

		formula := normalizeExpr(rule.Formula)
		fv, err := evalValue(formula, params)
		if err != nil {
			return 0, fmt.Errorf("evaluate formula for rule[%d] failed (expr=%q): %w", i, formula, err)
		}
		if fv.isBool {
			return 0, fmt.Errorf("evaluate formula for rule[%d] failed (expr=%q): formula did not evaluate to number", i, formula)
		}
		v := fv.num
		if v.IsNegative() {
			v = decimal.Zero
		}
		if rule.MaxPoints > 0 {
			maxD := decimal.NewFromInt(rule.MaxPoints)
			if v.GreaterThan(maxD) {
				v = maxD
			}
		}
		v = v.Ceil()
		if v.GreaterThan(decimal.NewFromInt(math.MaxInt64)) {
			return 0, fmt.Errorf("cost overflow int64: %s", v.String())
		}
		return v.IntPart(), nil
	}

	return 0, fmt.Errorf("no matching formula found")
}

package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/checker"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	"github.com/google/cel-go/common/types"
)

const (
	MaxExpressionLength = 2000
	maxExpressionCost   = 10_000
	maxRegexProgram     = 1_000

	varAmount      = "amount"
	varAsset       = "asset"
	varOperation   = "operation"
	varContext     = "context"
	varTime        = "time"
	varSource      = "source"
	varDestination = "destination"
	varInitiator   = "initiator"
	varMetadata    = "metadata"

	KeyAccount = "account"
	KeyGroup   = "group"
	KeyID      = "id"
)

// The caps of the request, which the contract enforces: the cost of a rule is estimated for the largest one.
const (
	MaxMetadataEntries     = 50
	MaxMetadataKeyLength   = 64
	MaxMetadataValueLength = 500
	MaxTextLength          = 255
)

// knownKeys are the only keys the request has in each of these maps. A rule that reads another one would never decide
// anything but review, so it is refused when it is saved.
var knownKeys = map[string][]string{
	varSource:      {KeyAccount, KeyGroup},
	varDestination: {KeyAccount, KeyGroup},
	varInitiator:   {KeyID},
}

var loadEnv = sync.OnceValues(func() (*cel.Env, error) {
	text := cel.MapType(cel.StringType, cel.StringType)
	return cel.NewEnv(
		cel.Variable(varAmount, cel.IntType),
		cel.Variable(varAsset, cel.StringType),
		cel.Variable(varOperation, cel.StringType),
		cel.Variable(varContext, cel.StringType),
		cel.Variable(varTime, cel.TimestampType),
		cel.Variable(varSource, text),
		cel.Variable(varDestination, text),
		cel.Variable(varInitiator, text),
		cel.Variable(varMetadata, text),
		cel.ParserExpressionSizeLimit(MaxExpressionLength),
		cel.ParserRecursionLimit(50),
		cel.RegexProgramSizeLimit(maxRegexProgram),
		cel.ASTValidators(cel.ValidateDurationLiterals(), cel.ValidateTimestampLiterals(), cel.ValidateRegexLiterals()),
	)
})

func compileExpression(expression string) (*cel.Env, *cel.Ast, error) {
	env, err := loadEnv()
	if err != nil {
		return nil, nil, err
	}
	checked, issues := env.Compile(expression)
	if issues.Err() != nil {
		return nil, nil, issues.Err()
	}
	if !checked.OutputType().IsExactType(cel.BoolType) {
		return nil, nil, fmt.Errorf("must answer true or false, not %s", checked.OutputType())
	}
	return env, checked, nil
}

func buildProgram(expression string) (cel.Program, MetadataReads, error) {
	env, checked, err := compileExpression(expression)
	if err != nil {
		return nil, MetadataReads{}, err
	}
	program, err := planProgram(env, checked)
	return program, readFields(checked).metadata(), err
}

// planProgram runs what is constant in the expression, so it refuses a constant that fails, such as int("a").
func planProgram(env *cel.Env, checked *cel.Ast) (cel.Program, error) {
	return env.Program(checked, cel.EvalOptions(cel.OptOptimize))
}

// checkExpression answers what is wrong with the rule, or nothing.
func checkExpression(rule Rule) string {
	env, checked, err := compileExpression(rule.Expression)
	if err != nil {
		return err.Error()
	}
	reads := readFields(checked)
	if err = errors.Join(reads.problems...); err != nil {
		return err.Error()
	}
	if reads.amount && rule.Asset == "" {
		return "a rule that reads amount must name its asset"
	}
	estimate, err := env.EstimateCost(checked, requestSizes{})
	if err != nil {
		return err.Error()
	}
	if estimate.Max > maxExpressionCost {
		return fmt.Sprintf("may cost %d to evaluate, over the ceiling of %d", estimate.Max, maxExpressionCost)
	}
	if _, err = planProgram(env, checked); err != nil {
		return err.Error()
	}
	return ""
}

// fieldReader finds what an expression reads of the request. It lets source, destination and initiator be read only by
// a known literal key.
type fieldReader struct {
	amount       bool
	allMetadata  bool
	metadataKeys []string
	problems     []error
}

func readFields(checked *cel.Ast) *fieldReader {
	reads := &fieldReader{}
	reads.walk(checked.NativeRep().Expr())
	return reads
}

func (r *fieldReader) metadata() MetadataReads {
	return MetadataReads{All: r.allMetadata, Keys: r.metadataKeys}
}

func (r *fieldReader) walk(e ast.Expr) {
	switch e.Kind() {
	case ast.IdentKind:
		r.readIdent(e.AsIdent())
	case ast.SelectKind:
		sel := e.AsSelect()
		if !r.readKey(sel.Operand(), sel.FieldName()) {
			r.walk(sel.Operand())
		}
	case ast.CallKind:
		r.walkCall(e.AsCall())
	case ast.ListKind:
		for _, element := range e.AsList().Elements() {
			r.walk(element)
		}
	case ast.MapKind:
		for _, entry := range e.AsMap().Entries() {
			r.walk(entry.AsMapEntry().Key())
			r.walk(entry.AsMapEntry().Value())
		}
	case ast.StructKind:
		for _, field := range e.AsStruct().Fields() {
			r.walk(field.AsStructField().Value())
		}
	case ast.ComprehensionKind:
		c := e.AsComprehension()
		for _, part := range []ast.Expr{c.IterRange(), c.AccuInit(), c.LoopCondition(), c.LoopStep(), c.Result()} {
			r.walk(part)
		}
	}
}

func (r *fieldReader) walkCall(call ast.CallExpr) {
	args := call.Args()
	if len(args) == 2 {
		switch call.FunctionName() {
		case operators.Index:
			if key, ok := readLiteral(args[1]); ok && r.readKey(args[0], key) {
				return
			}
		case operators.In:
			if key, ok := readLiteral(args[0]); ok && r.readKey(args[1], key) {
				return
			}
		}
	}
	if call.IsMemberFunction() {
		r.walk(call.Target())
	}
	for _, arg := range args {
		r.walk(arg)
	}
}

func (r *fieldReader) readIdent(name string) {
	name = strings.TrimPrefix(name, ".")
	r.amount = r.amount || name == varAmount
	r.allMetadata = r.allMetadata || name == varMetadata
	if keys, ok := knownKeys[name]; ok {
		r.problems = append(r.problems, fmt.Errorf("%s is read by one of its keys: %s", name, strings.Join(keys, ", ")))
	}
}

// readKey answers whether operand is a map read by this one key, and refuses a key that a map with known keys does not
// have.
func (r *fieldReader) readKey(operand ast.Expr, key string) bool {
	if operand.Kind() != ast.IdentKind {
		return false
	}
	name := strings.TrimPrefix(operand.AsIdent(), ".")
	if name == varMetadata {
		r.metadataKeys = append(r.metadataKeys, key)
		return true
	}
	keys, ok := knownKeys[name]
	if !ok {
		return false
	}
	if !slices.Contains(keys, key) {
		r.problems = append(r.problems, fmt.Errorf("%s has no field %q, only %s", name, key, strings.Join(keys, ", ")))
	}
	return true
}

func readLiteral(e ast.Expr) (string, bool) {
	if e.Kind() != ast.LiteralKind {
		return "", false
	}
	value, ok := e.AsLiteral().(types.String)
	return string(value), ok
}

// requestSizes gives the cost estimator the largest request the contract takes.
type requestSizes struct{}

func (requestSizes) EstimateSize(element checker.AstNode) *checker.SizeEstimate {
	path := element.Path()
	if len(path) == 0 {
		return nil
	}
	size := uint64(MaxTextLength)
	if path[0] == varMetadata {
		switch {
		case len(path) == 1:
			size = MaxMetadataEntries
		case path[1] == "@keys":
			size = MaxMetadataKeyLength
		default:
			size = MaxMetadataValueLength
		}
	}
	return &checker.SizeEstimate{Min: 0, Max: size}
}

func (requestSizes) EstimateCallCost(string, string, *checker.AstNode, []checker.AstNode) *checker.CallEstimate {
	return nil
}

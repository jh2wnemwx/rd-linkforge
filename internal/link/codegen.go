package link

// CodeGenerator hands out random short codes. A generator is safe for
// concurrent use. It is declared here, by its consumer;
// *shortid.CodeGenerator from pkg/shortid satisfies it.
type CodeGenerator interface {
	Next() (string, error)
}

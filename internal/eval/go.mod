module znkr.io/diff/internal/eval

go 1.27.0

require (
	github.com/aymanbagabas/go-udiff v0.4.2
	github.com/kylelemons/godebug v1.1.0
	github.com/mb0/diff v0.0.0-20131118162322-d8d9a906c24d
	github.com/rogpeppe/go-internal v1.16.0
	github.com/sergi/go-diff v1.4.5
	golang.org/x/term v0.49.0
	golang.org/x/tools v0.51.0
	znkr.io/diff v1.0.1
)

require golang.org/x/sys v0.51.0 // indirect

replace znkr.io/diff => ../..

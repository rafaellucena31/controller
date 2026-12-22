//go:build !android && !ios && !corelib

// controller-mobile é o núcleo do COMPILOT compilado como biblioteca nativa
// (c-shared) para a app móvel em Flutter. Expõe quatro funções em
// C — CoreStart, CoreStop, CoreStopAll e CoreFree — definidas em bridge.go para android e ios.
//
// Fora de android/ios este é apenas um stub, para que `go build ./...` e os
// testes continuem a passar sem o toolchain nativo. Como compilar a biblioteca
// está em mobile/DESIGN.md.
package main

import "fmt"

func main() {
	fmt.Println("controller-mobile: compilar com -buildmode=c-shared para android/ios (ver mobile/DESIGN.md)")
}

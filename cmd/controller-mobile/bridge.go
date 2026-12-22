//go:build android || ios || corelib

// bridge.go expõe o núcleo (internal/mobilecore) como quatro funções em C, para
// a app Flutter as chamar por dart:ffi. O ciclo de vida é simples: CoreStart
// recebe a configuração em JSON e devolve {"url","token"} ou {"error"};
// CoreStop para o núcleo desse token (há um por hub ligado); CoreStopAll para
// todos; CoreFree liberta uma string devolvida por CoreStart.
//
// As strings devolvidas são alocadas em C (C.CString) e têm de ser libertadas
// pelo lado Dart com CoreFree, uma vez lido o conteúdo.
package main

/*
#include <stdlib.h>
*/
import "C"

import (
	"unsafe"

	"app/internal/mobilecore"
)

//export CoreStart
func CoreStart(configJSON *C.char) *C.char {
	return C.CString(mobilecore.StartJSON(C.GoString(configJSON)))
}

//export CoreStop
func CoreStop(token *C.char) {
	mobilecore.StopJSON(C.GoString(token))
}

//export CoreStopAll
func CoreStopAll() {
	mobilecore.StopAll()
}

//export CoreFree
func CoreFree(p *C.char) {
	C.free(unsafe.Pointer(p))
}

func main() {}

// Package secure implementa o canal cifrado e autenticado entre cliente e servidor.
package secure

import "golang.org/x/crypto/argon2"

// kdfSalt é fixo para que cliente e servidor derivem a mesma chave a partir
// da password sem trocar nada em claro. A força vem do custo do Argon2id e do
// facto de só ser possível adivinhar a password online, contra o servidor.
const kdfSalt = "controller/v1/psk"

// DeriveKey transforma a password numa chave pré-partilhada de 32 bytes.
func DeriveKey(password string) []byte {
	return argon2.IDKey([]byte(password), []byte(kdfSalt), 3, 64*1024, 4, 32)
}

// DeriveShareKey é a chave de um link de coworking: precisa da password e do
// segredo que vai no link. Sem o segredo, que nunca chega ao relay, nem quem
// gravasse o tráfego podia experimentar passwords por fora.
func DeriveShareKey(password, secret string) []byte {
	return argon2.IDKey([]byte(password), []byte("cowork/v1/"+secret), 3, 64*1024, 4, 32)
}

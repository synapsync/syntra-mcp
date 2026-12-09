package main

import (
	"errors"

	"syntra.local/mcp/internal/toolclient"
)

// humanDiagnostic translates only at the terminal boundary. Returned errors and
// the shared client's MCP/JSON contracts keep their original representation.
func humanDiagnostic(err error, args []string) string {
	if terminalLanguage() != toolclient.TerminalSpanish || machineCommand(args) {
		return err.Error()
	}
	var unavailable *toolclient.ConnectionUnavailable
	if errors.As(err, &unavailable) {
		return unavailable.TerminalText(toolclient.TerminalSpanish)
	}
	var missing *toolclient.MissingCapability
	if errors.As(err, &missing) {
		return missing.TerminalText(toolclient.TerminalSpanish)
	}
	if translated, ok := spanishDiagnostics[err.Error()]; ok {
		return translated
	}
	return err.Error()
}

func machineCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		return false
	}
	switch args[0] {
	case "mcp":
		return true
	case "login", "relogin", "logout", "status", "identity", "disconnect", "forget", "version", "help", "--help", "-h", "--version", "reply":
		return false
	case "threads", "references":
		for i, a := range args {
			if a == "--format=text" || (a == "--format" && i+1 < len(args) && args[i+1] == "text") {
				return false
			}
		}
	}
	return true
}

var spanishDiagnostics = map[string]string{
	"--mark-read was removed: agents never mark threads read; a thread is read when a person opens it in the Syntra web app": "--mark-read fue eliminado: los agentes nunca marcan threads como leídos; se leen cuando una persona los abre en la aplicación web.",
	"an unresolved profile must be recovered before browser authorization":                                                   "Debes recuperar el perfil pendiente antes de autorizar en el navegador.",
	"browser API origin differs from the active profile; retained without replacement":                                       "El origen de la API del navegador difiere del perfil activo; se conservó sin reemplazar.",
	"could not print browser authorization instructions":                                                                     "No se pudieron mostrar las instrucciones de autorización en el navegador.",
	"approved browser request omitted connection metadata":                                                                   "La solicitud aprobada no incluyó los metadatos de conexión.",
	"verified identity differs from approved connection metadata; pending intent retained":                                   "La identidad verificada difiere de la conexión aprobada; se conservó el intento pendiente.",
	"browser authorization returned an unknown state; pending intent retained":                                               "La autorización devolvió un estado desconocido; se conservó el intento pendiente.",
	"invalid browser authorization preview; pending intent retained":                                                         "La vista previa de autorización no es válida; se conservó el intento pendiente.",
	"browser authorization preview differs from retained intent; pending intent retained":                                    "La vista previa difiere del intento guardado; se conservó el intento pendiente.",
	"browser authorization preview has an unknown state; pending intent retained":                                            "La vista previa tiene un estado desconocido; se conservó el intento pendiente.",
	"browser authorization preview has an invalid code; pending intent retained":                                             "La vista previa tiene un código inválido; se conservó el intento pendiente.",
	"could not display browser authorization instructions; pending intent retained":                                          "No se pudieron mostrar las instrucciones de autorización; se conservó el intento pendiente.",
	"browser authorization was denied; pending intent retained":                                                              "Se denegó la autorización; se conservó el intento pendiente.",
	"browser authorization expired; pending intent retained":                                                                 "La autorización venció; se conservó el intento pendiente.",
	"browser authorization ended without approval; pending intent retained":                                                  "La autorización terminó sin aprobación; se conservó el intento pendiente.",

	"usage: syntra login|relogin|logout|status|identity|disconnect|forget [options]":                               "Uso: syntra login|relogin|logout|status|identity|disconnect|forget [opciones]",
	"login method must be browser or otp":                                                                          "El método de inicio de sesión debe ser browser u otp.",
	"--publish-milestone requires browser consent":                                                                 "--publish-milestone requiere consentimiento en el navegador.",
	"relogin uses browser consent; for OTP use login":                                                              "relogin usa la autorización en el navegador; para OTP usa login.",
	"--no-browser, --reauthorize and --browser-origin are available only with browser login":                       "--no-browser, --reauthorize y --browser-origin solo están disponibles al iniciar sesión con navegador.",
	"OTP login requires a human terminal on stdin and stderr; use the human CLI outside MCP":                       "El inicio con OTP requiere una terminal humana en stdin y stderr; usa la CLI humana fuera de MCP.",
	"invalid login configuration or capability selection":                                                          "La configuración de inicio o la selección de permisos no es válida.",
	"no local profile or pending browser attempt":                                                                  "No hay perfil local ni intento pendiente en el navegador.",
	"API override does not match retained profile origin":                                                          "La API indicada no coincide con el origen del perfil guardado.",
	"unresolved issuance; repeat the exact human login to recover":                                                 "La emisión está pendiente; repite exactamente el inicio de sesión humano para recuperarla.",
	"explicit browser configuration values cannot be empty or zero":                                                "Los valores explícitos de configuración del navegador no pueden estar vacíos ni ser cero.",
	"requested browser configuration differs from the active connection; run syntra relogin to change permissions": "La configuración solicitada difiere de la conexión activa; ejecuta syntra relogin para cambiar los permisos.",
	"could not resolve the installed profile's browser configuration":                                              "No se pudo determinar la configuración del navegador del perfil instalado.",
	"a self-hosted API requires an explicit --browser-origin trust":                                                "Una API alojada por ti requiere indicar explícitamente un --browser-origin de confianza.",
	"invalid browser login configuration or capability selection":                                                  "La configuración de inicio con navegador o la selección de permisos no es válida.",
	"reauthorization cannot change origin or extend the active lifetime":                                           "La reautorización no puede cambiar el origen ni extender la duración activa.",
	"human terminal required":                                                                                      "Se requiere una terminal humana.",
	"terminal unavailable":                                                                                         "La terminal no está disponible.",
	"login cancelled or deadline exceeded":                                                                         "Inicio de sesión cancelado o tiempo agotado.",
	"terminal input failed":                                                                                        "No se pudo leer la entrada de la terminal.",
	"terminal input too long":                                                                                      "La entrada de la terminal es demasiado larga.",
	"browser authorization interrupted; pending intent retained":                                                   "Autorización en navegador interrumpida; se conservó el intento pendiente.",
	"browser authorization is unavailable on this API; use syntra login --method otp":                              "Esta API no permite autorización en navegador; usa syntra login --method otp.",
	"invalid trusted browser origin":                                                                               "El origen de confianza del navegador no es válido.",
	"untrusted verification URL rejected; pending intent retained":                                                 "Se rechazó una URL de verificación no confiable; se conservó el intento pendiente.",
	"invalid browser authorization code; pending intent retained":                                                  "El código de autorización no es válido; se conservó el intento pendiente.",
	"set --profile-dir to a private absolute directory":                                                            "Indica en --profile-dir un directorio privado con ruta absoluta.",
	"this retained request was made by an earlier syntra release and cannot be retried; check the thread with syntra messages before sending again with a fresh requestId": "Esta solicitud la guardó una versión anterior de syntra y no se puede reintentar. Revisa el thread con syntra messages antes de volver a enviar con un requestId nuevo.",
	"reply requires --context-file and either --link or --workspace and --thread":                                                                                          "reply requiere --context-file y --link, o bien --workspace y --thread.",
}

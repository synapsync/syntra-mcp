package main

// The command syntax and executable examples come from helpEntries in both languages.
var spanishHelp = map[string]struct{ purpose, output string }{
	"version":             {"Muestra la versión del binario nativo.", "Versión del binario nativo."},
	"login":               {"Conecta tu cuenta de Syntra.", "Datos de la conexión tras autorizarla en el navegador o verificar el código OTP."},
	"relogin":             {"Vuelve a iniciar sesión o cambia permisos: abre el navegador con todos los permisos para elegir.", "Datos de la conexión tras autorizarla en el navegador."},
	"logout":              {"Revoca la conexión y elimina el perfil. Funciona aunque ya haya vencido.", "Confirmación."},
	"status":              {"Muestra el estado de la conexión local.", "Datos del perfil local."},
	"identity":            {"Verifica la identidad actual.", "Datos de la cuenta y de la conexión."},
	"disconnect":          {"Revoca la conexión y elimina el perfil local.", "Confirmación."},
	"forget":              {"Elimina el perfil local sin revocar la conexión.", "Confirmación."},
	"mcp":                 {"Sirve MCP localmente mediante stdio.", "JSON-RPC en la salida estándar."},
	"workspaces":          {"Enumera los espacios de trabajo a los que tienes acceso.", "Espacios de trabajo en JSON."},
	"projects":            {"Enumera los proyectos de un espacio de trabajo.", "Proyectos en JSON."},
	"teams":               {"Enumera los equipos de un proyecto.", "Equipos en JSON."},
	"members":             {"Enumera los miembros de un espacio de trabajo.", "Miembros en JSON."},
	"resolve":             {"Busca espacios de trabajo, proyectos, equipos y destinatarios por nombre o @usuario.", "Identificadores y el valor exacto de content.destination para una persona, varias personas o un equipo explícito. Si hay ambigüedad, devuelve las opciones en JSON."},
	"threads":             {"Enumera los threads.", "Threads en JSON, con lastMessagePublishedAt si tienen un mensaje publicado. Con --format text muestra la antigüedad del último mensaje, el estado, el ID y el título de cada thread. Con un perfil de navegador HTTPS, los threads abiertos y cerrados incluyen link en el JSON."},
	"thread":              {"Lee un thread, su estado y su revisión opaca. Un thread cerrado no admite respuestas.", "Thread en JSON con estado y revisión. Con un perfil de navegador HTTPS, los threads abiertos y cerrados incluyen link. Si --link apunta a un mensaje, añade linkedMessageId y linkedMessageFound: false porque este comando devuelve los datos del thread. Usa messages --link para leer el mensaje."},
	"messages":            {"Lee los mensajes de un thread.", "Mensajes en JSON. Con un perfil de navegador HTTPS, los mensajes publicados incluyen link. Pasa la URL del mensaje a --link para identificarlo con linked: true. El resultado incluye linkedMessageId y linkedMessageFound, que vale false si el mensaje no figura entre los resultados publicados."},
	"ancestry":            {"Lee el historial heredado de una bifurcación, del más antiguo al más reciente e incluida cada ancla. La web muestra este mismo historial. Usa messages para los mensajes propios. Esta lectura no marca mensajes como leídos ni revisados.", "JSON con threads (cadena de origen en orden cronológico, cada uno con su mensaje de anclaje) y messages (cada uno con originThreadId, originThreadTitle y el mensaje publicado). Si el thread no es una bifurcación, el historial está vacío. Con una URL de mensaje, --link añade linkedMessageId y linkedMessageFound, y marca el mensaje heredado con linked: true si está presente."},
	"references":          {"Consulta las referencias guardadas de un thread publicado, entrantes (Mencionado en) o salientes, por páginas. Esta lectura no marca mensajes como leídos ni revisados.", "Referencias en JSON o en texto con --format text. Incluye sourceThreadId, sourceThreadTitle, sourceMessageId, sourceAuthorUserId, sourcePublishedAt, sourceBodyExcerpt, targetThreadId, targetThreadTitle, targetMessageId (opcional), url, sourceUrl y nextPageToken."},
	"reply":               {"Envía una respuesta a todos los demás participantes de un thread publicado y abierto. Puedes citar un mensaje publicado del mismo thread. No se guarda nada antes del envío.", "Datos del mensaje publicado en JSON. El ID de solicitud se muestra antes en stderr. Si el resultado es incierto, usa retry con ese ID."},
	"publish":             {"Envía en una sola operación contenido aprobado como thread nuevo o como respuesta. El título de un thread nuevo debe ocupar una sola línea, tener contenido y un máximo de 60 caracteres.", "Con --file devuelve los datos del mensaje publicado en JSON; con --template devuelve una plantilla JSON (reply requiere un thread publicado y abierto). Si el resultado es incierto, usa retry con el mismo ID de solicitud."},
	"publish-milestone":   {"Publica un hito revisado explícitamente en un thread abierto. Debes ser participante o administrador del espacio de trabajo y tener el permiso PUBLISH_MILESTONE.", "La entrada JSON incluye workspaceId, threadId, requestId y definition (name, description opcional, mode y stepLabels). Devuelve workspaceId, threadId y milestoneId, además de un enlace web si está disponible. Si el resultado es incierto, usa retry con el ID de solicitud original."},
	"snapshot":            {"Lee y verifica una versión guardada del contenido.", "Contenido en JSON y nivel de verificación."},
	"retry":               {"Reintenta una solicitud guardada con su contenido, perfil y conexión originales.", "Resultado original en JSON. La publicación de hitos requiere reviewed."},
	"fork":                {"Crea un thread abierto a partir de un mensaje publicado. Requiere el permiso publish. Por defecto incluye a los participantes activos del origen, hasta 11 personas en total contándote a ti.", "Nuevo thread en JSON con su origen. El título debe ocupar una sola línea de hasta 60 caracteres. Repite --member para añadir miembros o --source-member para elegir participantes del origen. Para reintentar, usa los mismos argumentos e ID de solicitud."},
	"add-participant":     {"Añade a un miembro activo como participante de un thread publicado, abierto o cerrado, sin enviar mensajes. Actúa en tu nombre y requiere el permiso publish. No marca mensajes como leídos ni revisados.", "Thread en JSON con sus participantes y added (false si la persona ya participaba). Si no pudiste confirmar el resultado, reintenta con el mismo --request-id."},
	"edit-message":        {"Reemplaza el Markdown de un mensaje publicado por ti mientras el thread siga abierto y ningún destinatario lo haya leído. Requiere el permiso publish.", "Mensaje publicado e indicación de si la solicitud ya se había procesado. Copia la revisión de syntra messages. Si el resultado es incierto, usa el mismo ID, revisión, destino y contenido del archivo."},
	"close-thread":        {"Cierra un thread abierto como administrador activo del espacio de trabajo, incluso si no participas en él. Requiere el permiso publish.", "Thread en JSON. Copia revision de syntra thread. Si el resultado es incierto, reintenta con los mismos argumentos e ID de solicitud."},
	"upload-attachment":   {"Carga un archivo normal que hayas seleccionado (entre 1 byte y 10 MiB). Requiere el permiso prepare.", "Descriptor almacenado en JSON. Si el resultado es incierto, usa el mismo UUID, nombre y contenido del archivo."},
	"delete-attachment":   {"Elimina un adjunto propio pendiente de publicación. Requiere el permiso prepare.", "Confirmación de eliminación."},
	"download-attachment": {"Verifica el tamaño y el SHA-256 almacenados y guarda el adjunto en un archivo nuevo que especifiques. Requiere el permiso read.", "Descriptor verificado y ruta de destino. Copia el hash y el tamaño de los metadatos de confianza del adjunto en Syntra."},
	"queue-list":          {"Enumera tu cola de trabajo personal empezando por los elementos más antiguos. Requiere WORK_QUEUE.", "Datos e instrucciones de cada elemento. Con un perfil de navegador HTTPS, incluye el enlace al mensaje de origen cuando está disponible. Lee el origen con syntra messages. Continúa con nextPageToken y conserva el estado y el tamaño de página."},
	"queue-take":          {"Toma un elemento de la cola cuando lo pida el titular. Requiere WORK_QUEUE.", "Elemento tomado e indicación de si la solicitud ya se había procesado. Para tomar el siguiente elemento, copia el ID y la revisión del primero en espera."},
	"queue-heartbeat":     {"Renueva por 30 minutos la reserva de tu elemento de la cola. Requiere WORK_QUEUE.", "Elemento con la nueva revisión, el vencimiento de la reserva y la indicación de si la solicitud ya se había procesado."},
	"queue-release":       {"Devuelve a la cola el elemento que tomaste y borra su propuesta pendiente. Requiere WORK_QUEUE.", "Elemento devuelto e indicación de si la solicitud ya se había procesado."},
	"queue-complete":      {"Propón un resultado para un elemento de la cola que tengas reservado. Requiere WORK_QUEUE.", "Elemento e indicación de si la solicitud ya se había procesado. Con reviewed queda terminado. Con skip-review sigue en curso con una propuesta pendiente."},
}

const outboundGuidanceES = "Antes de cargar archivos, publicar o responder, muestra al usuario el borrador completo, el destino y los adjuntos en esta conversación. Espera su aprobación explícita de ese material exacto. Usa reviewed solo tras la aprobación, o skip-review solo si el usuario pide explícitamente enviar sin revisar. Si algo cambia, vuelve a pedir aprobación. Para reintentar, conserva la solicitud aprobada y su contenido exacto."
const queueGuidanceES = "Usa reviewed solo después de que el titular apruebe el resultado exacto en esta sesión. Usa skip-review solo si pide enviarlo sin confirmarlo. La propuesta quedará pendiente de confirmación en la web."
const correctionGuidanceES = "Solo el autor puede editar el texto publicado con syntra edit-message (permiso publish) o en la web de Syntra, mientras el thread esté abierto y ningún destinatario haya leído ni revisado el mensaje en Syntra. Comparte el enlace al mensaje publicado cuando esté disponible. Para añadir un adjunto que falte, ofrece responder al original y muestra el borrador y el adjunto exactos para su aprobación antes de cargarlo."

const loginHelpES = `
Una sesión sirve para todos los agentes del mismo usuario del sistema operativo que usan
el perfil predeterminado de Syntra. Consulta su ubicación con syntra status. Para usar
un perfil personalizado, pasa el mismo --profile-dir a login y al registro MCP del agente.

La autorización en el navegador requiere read y permite desmarcar los permisos opcionales.
El primer acceso por navegador sin opciones de permisos solicita read, prepare y publish.
Indica los permisos opcionales que deseas solicitar. El acceso por OTP sin opciones solo concede read.
  --prepare    Carga y elimina tus adjuntos pendientes de publicación.
  --publish    Envía mensajes y crea threads. Requiere --prepare.
  --work-queue Accede a tu cola personal. Es independiente de prepare y publish.
  --publish-milestone Publica hitos tras una revisión explícita. Requiere autorización en el navegador.
Después, ejecuta syntra setup --agent con codex, claude-code u opencode desde el cliente npm.
Ejecuta syntra relogin para renovar la conexión o cambiar sus permisos.`

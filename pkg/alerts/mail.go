package alerts

import "html"

type mailText struct{ title, text string }

var mailTexts = map[Kind]struct{ en, de mailText }{
	Disk: {
		mailText{"The disk with the data folder is nearly full", "Please free some space on the disk of the data folder. When it is full, uploads and changes fail."},
		mailText{"Die Festplatte mit dem Datenordner ist fast voll", "Bitte gib auf der Festplatte des Datenordners Platz frei. Wenn sie voll ist, schlagen Uploads und Änderungen fehl."},
	},
	Queue: {
		mailText{"Background tasks keep failing", "The admin area lists the tasks with their errors under \"Background tasks\"."},
		mailText{"Hintergrundaufgaben schlagen wiederholt fehl", "Der Adminbereich zeigt die Aufgaben mit ihren Fehlern unter \"Hintergrundaufgaben\"."},
	},
	Database: {
		mailText{"The database reports errors", "Please look at the log of the server and check the disk. Keep your latest backup until the problem is solved."},
		mailText{"Die Datenbank meldet Fehler", "Bitte sieh ins Protokoll des Servers und prüfe die Festplatte. Behalte deine letzte Sicherung, bis das Problem gelöst ist."},
	},
	Checksum: {
		mailText{"A stored file is damaged", "The content of a file changed, but not its size and date. The log of the server names it. Nothing was changed: please check the disk and take the file from a backup."},
		mailText{"Eine gespeicherte Datei ist beschädigt", "Der Inhalt einer Datei hat sich geändert, ihre Grösse und ihr Datum aber nicht. Das Protokoll des Servers nennt sie. Es wurde nichts verändert: Bitte prüfe die Festplatte und hole die Datei aus einer Sicherung."},
	},
	Mail: {
		mailText{"E-mails cannot be sent", ""},
		mailText{"E-Mails können nicht verschickt werden", ""},
	},
}

func mailFor(kind Kind, german bool, site, url string) (title, body string) {
	text, why := mailTexts[kind].en, "You get this message once until the problem is solved. It can be switched off in the settings under \"Server\"."
	if german {
		text, why = mailTexts[kind].de, "Du bekommst diese Nachricht einmal, bis das Problem gelöst ist. In den Einstellungen unter \"Server\" lässt sie sich abschalten."
	}
	address := html.EscapeString(url)
	return site + ": " + text.title,
		"<p><strong>" + html.EscapeString(text.title) + "</strong></p><p>" + html.EscapeString(text.text) + "</p><p><a href=\"" +
			address + "\">" + address + "</a></p><p><small>" + html.EscapeString(why) + "</small></p>"
}

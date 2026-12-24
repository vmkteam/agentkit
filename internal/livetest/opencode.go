package livetest

import "regexp"

// opencodeService are the values of a record of the service of opencode that
// tell the machine or a secret: the name of the machine in GET /api/info, a
// key of a provider in the settings of the models of GET /api/model, and any
// other field named as a secret is, in any case. The fields are replaced in
// the text of the line.
var opencodeService = []field{
	{regexp.MustCompile(`"hostname":"[^"]*"`), `"hostname":"` + hostHolder + `"`},
	{regexp.MustCompile(`(?i)"(api_?key|(?:access_|refresh_)?token|secret|password|authorization)":"[^"]*"`), `"${1}":"key"`},
}

// OpencodeServiceLine is a line of a record of the service of opencode — a
// call with its answer, an event — without the machine and the keys: the
// sanitizer takes the paths and the names out after it.
func OpencodeServiceLine(line []byte) []byte {
	return replaceFields(line, opencodeService)
}

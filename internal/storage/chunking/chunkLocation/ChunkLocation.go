package chunkLocation

import (
	"regexp"

	"github.com/forceu/gokapi/internal/configuration"
	"github.com/forceu/gokapi/internal/helper"
)

func GetFilePath(id string) string {
	return configuration.Get().DataDir + "/chunk-" + SanitiseUuid(id)
}

var regexUuidInput = regexp.MustCompile("[^a-zA-Z0-9-]")

func SanitiseUuid(input string) string {
	return regexUuidInput.ReplaceAllString(input, "_")
}

// ChunkFileExists returns true if a file exists for the given chunk ID
func ChunkFileExists(id string) bool {
	exists, err := helper.FileExists(GetFilePath(id))
	helper.Check(err)
	return exists
}

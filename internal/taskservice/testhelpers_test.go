package taskservice

import "os"

func writeText(path, text string) error {
	return os.WriteFile(path, []byte(text), 0o644)
}

func statFile(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

package main

import (
	"fmt"
	"io/fs"
	"io/ioutil"
	"path/filepath"
	"strings"
)

func main() {
	err := filepath.Walk(".", func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".go") {
			data, e := ioutil.ReadFile(path)
			if e != nil {
				return e
			}
			content := string(data)
			replaced := strings.ReplaceAll(content, "github.com/YasserTalty/Reverse-Proxy", "github.com/YasserTalty/Reverse-Proxy")
			if replaced != content {
				fmt.Println("updating", path)
				if writeErr := ioutil.WriteFile(path, []byte(replaced), 0644); writeErr != nil {
					return writeErr
				}
			}
		}
		return nil
	})
	if err != nil {
		panic(err)
	}
}

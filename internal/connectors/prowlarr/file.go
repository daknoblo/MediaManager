package prowlarr

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
)

// readFile reads an NZB file and makes sure that it is one: indexers answer with a
// page or a message of their own when something is wrong.
func readFile(body io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, MaxFile+1))
	if err != nil {
		return nil, ErrIndexer
	}
	if len(raw) > MaxFile {
		return nil, ErrFile
	}
	return raw, check(raw)
}

func check(raw []byte) error {
	d := xml.NewDecoder(bytes.NewReader(raw))
	d.Strict = false
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	files, root := 0, ""
	for {
		token, err := d.Token()
		if err != nil {
			if err == io.EOF && root == "nzb" && files > 0 {
				return nil
			}
			return ErrFile
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		name := strings.ToLower(start.Name.Local)
		if root == "" {
			root = name
			if root == "error" {
				return refusal(start)
			}
			if root != "nzb" {
				return ErrFile
			}
			continue
		}
		if name == "file" {
			files++
		}
	}
}

// refusal translates the error codes of the Newznab interface.
func refusal(e xml.StartElement) error {
	for _, a := range e.Attr {
		if strings.EqualFold(a.Name.Local, "code") {
			switch a.Value {
			case "429", "500", "501":
				return ErrLimit
			case "300":
				return ErrGone
			}
		}
	}
	return ErrIndexer
}

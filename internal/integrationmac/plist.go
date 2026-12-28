package integrationmac

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

// infoPlist is the subset of an app/extension Info.plist this adapter reads.
type infoPlist struct {
	BundleIdentifier string           `json:"CFBundleIdentifier"`
	DocumentTypes    []documentType   `json:"CFBundleDocumentTypes"`
	Extension        *nsExtensionInfo `json:"NSExtension"`
}

type documentType struct {
	TypeName        string   `json:"CFBundleTypeName"`
	Role            string   `json:"CFBundleTypeRole"`
	HandlerRank     string   `json:"LSHandlerRank"`
	ItemContentType []string `json:"LSItemContentTypes"`
	Extensions      []string `json:"CFBundleTypeExtensions"`
}

type nsExtensionInfo struct {
	PointIdentifier string `json:"NSExtensionPointIdentifier"`
	PrincipalClass  string `json:"NSExtensionPrincipalClass"`
}

// openWithState is the read-only static Open With declaration state.
type openWithState struct {
	Alternate int
	Default   int
}

func (s openWithState) present() bool { return s.Alternate > 0 }

func validAlternate(dt documentType) bool {
	if dt.Role != "Viewer" || dt.HandlerRank != "Alternate" {
		return false
	}
	if len(dt.ItemContentType) > 0 {
		for _, uti := range dt.ItemContentType {
			if strings.TrimSpace(uti) == "" {
				return false
			}
		}
		return true
	}
	if len(dt.Extensions) > 0 {
		for _, ext := range dt.Extensions {
			if strings.TrimSpace(ext) == "" {
				return false
			}
		}
		return true
	}
	return false
}

func parseOpenWith(types []documentType) openWithState {
	var state openWithState
	for _, dt := range types {
		if validAlternate(dt) {
			state.Alternate++
			continue
		}
		if dt.HandlerRank == "Default" || dt.HandlerRank == "" {
			state.Default++
		}
	}
	return state
}

// parseInfoPlistJSON parses the compact JSON emitted by plutil. The output is
// larger than the policy limit, so the runner output cap (1 MiB) is the only
// size limit.
func parseInfoPlistJSON(data []byte) (infoPlist, error) {
	if len(data) == 0 || len(data) > maxCommandOutput {
		return infoPlist{}, fmt.Errorf("%w: empty or oversized Info.plist JSON", ErrMalformedResult)
	}
	var plist infoPlist
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&plist); err != nil {
		return infoPlist{}, fmt.Errorf("%w: Info.plist JSON is malformed", ErrMalformedResult)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return infoPlist{}, fmt.Errorf("%w: Info.plist JSON has trailing data", ErrMalformedResult)
	}
	return plist, nil
}

// parseEntitlementsXML parses the XML plist printed by
// "codesign -d --entitlements - --xml". Only the generic plist value tree is
// parsed; the caller extracts the keys it needs.
func parseEntitlementsXML(data []byte) (map[string]any, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}
	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	dec.Strict = true
	var root map[string]any
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: entitlements XML is malformed", ErrMalformedResult)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if start.Name.Local != "plist" {
			return nil, fmt.Errorf("%w: entitlements XML has no plist root", ErrMalformedResult)
		}
		value, err := parsePlistValue(dec, "plist")
		if err != nil {
			return nil, err
		}
		dict, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: entitlements plist root is not a dictionary", ErrMalformedResult)
		}
		root = dict
		// Consume the </plist> end element.
		closed := false
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("%w: entitlements XML is truncated", ErrMalformedResult)
			}
			switch t := tok.(type) {
			case xml.EndElement:
				if t.Name.Local != "plist" {
					return nil, fmt.Errorf("%w: entitlements XML has an unexpected end element", ErrMalformedResult)
				}
				closed = true
			case xml.CharData, xml.Comment:
				continue
			default:
				return nil, fmt.Errorf("%w: entitlements XML has unexpected content after the root value", ErrMalformedResult)
			}
			if closed {
				break
			}
		}
		break
	}
	if root == nil {
		return nil, fmt.Errorf("%w: entitlements XML has no plist root", ErrMalformedResult)
	}
	// Only whitespace and EOF may follow the root element.
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: entitlements XML is malformed", ErrMalformedResult)
		}
		if _, ok := tok.(xml.CharData); ok {
			continue
		}
		if _, ok := tok.(xml.Comment); ok {
			continue
		}
		return nil, fmt.Errorf("%w: entitlements XML has trailing data", ErrMalformedResult)
	}
	return root, nil
}

// parsePlistValue parses one plist element. The parent element has already
// been consumed; name is the expected element name.
func parsePlistValue(dec *xml.Decoder, parent string) (any, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: truncated plist", ErrMalformedResult)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "dict":
				return parsePlistDict(dec)
			case "array":
				return parsePlistArray(dec)
			case "string", "integer", "real", "date", "data":
				var text string
				if err := dec.DecodeElement(&text, &t); err != nil {
					return nil, fmt.Errorf("%w: malformed plist scalar", ErrMalformedResult)
				}
				return text, nil
			case "true":
				if err := dec.Skip(); err != nil {
					return nil, fmt.Errorf("%w: malformed plist boolean", ErrMalformedResult)
				}
				return true, nil
			case "false":
				if err := dec.Skip(); err != nil {
					return nil, fmt.Errorf("%w: malformed plist boolean", ErrMalformedResult)
				}
				return false, nil
			default:
				return nil, fmt.Errorf("%w: unknown plist element", ErrMalformedResult)
			}
		case xml.EndElement:
			if t.Name.Local == parent {
				return nil, fmt.Errorf("%w: plist container has no value", ErrMalformedResult)
			}
			return nil, fmt.Errorf("%w: unexpected plist end element", ErrMalformedResult)
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, fmt.Errorf("%w: unexpected plist text", ErrMalformedResult)
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			continue
		default:
			return nil, fmt.Errorf("%w: unexpected plist token", ErrMalformedResult)
		}
	}
}

func parsePlistDict(dec *xml.Decoder) (map[string]any, error) {
	out := map[string]any{}
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: truncated plist dictionary", ErrMalformedResult)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local != "dict" {
				return nil, fmt.Errorf("%w: unexpected plist dictionary end", ErrMalformedResult)
			}
			return out, nil
		case xml.StartElement:
			if t.Name.Local != "key" {
				return nil, fmt.Errorf("%w: plist dictionary entry is not a key", ErrMalformedResult)
			}
			var key string
			if err := dec.DecodeElement(&key, &t); err != nil {
				return nil, fmt.Errorf("%w: malformed plist dictionary key", ErrMalformedResult)
			}
			if _, dup := out[key]; dup {
				return nil, fmt.Errorf("%w: duplicate plist dictionary key", ErrMalformedResult)
			}
			value, err := parsePlistValue(dec, "dict")
			if err != nil {
				return nil, err
			}
			out[key] = value
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, fmt.Errorf("%w: unexpected plist dictionary text", ErrMalformedResult)
			}
		case xml.Comment:
			continue
		default:
			return nil, fmt.Errorf("%w: unexpected plist dictionary token", ErrMalformedResult)
		}
	}
}

func parsePlistArray(dec *xml.Decoder) ([]any, error) {
	out := []any{}
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: truncated plist array", ErrMalformedResult)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local != "array" {
				return nil, fmt.Errorf("%w: unexpected plist array end", ErrMalformedResult)
			}
			return out, nil
		case xml.StartElement:
			var value any
			var err error
			switch t.Name.Local {
			case "dict":
				value, err = parsePlistDict(dec)
			case "array":
				value, err = parsePlistArray(dec)
			case "string", "integer", "real", "date", "data":
				var text string
				if derr := dec.DecodeElement(&text, &t); derr != nil {
					return nil, fmt.Errorf("%w: malformed plist scalar", ErrMalformedResult)
				}
				value = text
			case "true":
				if serr := dec.Skip(); serr != nil {
					return nil, fmt.Errorf("%w: malformed plist boolean", ErrMalformedResult)
				}
				value = true
			case "false":
				if serr := dec.Skip(); serr != nil {
					return nil, fmt.Errorf("%w: malformed plist boolean", ErrMalformedResult)
				}
				value = false
			default:
				return nil, fmt.Errorf("%w: unknown plist array element", ErrMalformedResult)
			}
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, fmt.Errorf("%w: unexpected plist array text", ErrMalformedResult)
			}
		case xml.Comment:
			continue
		default:
			return nil, fmt.Errorf("%w: unexpected plist array token", ErrMalformedResult)
		}
	}
}

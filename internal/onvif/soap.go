package onvif

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strings"
)

// XML namespaces of the services this package serves.
const (
	nsDevice = "http://www.onvif.org/ver10/device/wsdl"
	nsMedia  = "http://www.onvif.org/ver10/media/wsdl"
	nsMedia2 = "http://www.onvif.org/ver20/media/wsdl"
	nsPTZ    = "http://www.onvif.org/ver20/ptz/wsdl"
	nsIO     = "http://www.onvif.org/ver10/deviceIO/wsdl"
	nsWSD    = "http://schemas.xmlsoap.org/ws/2005/04/discovery"
)

// node is one element of a parsed XML document.
type node struct {
	name     xml.Name
	attrs    []xml.Attr
	text     string
	children []*node
}

// parseXML returns the root element of b.
func parseXML(b []byte) (*node, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	root := &node{}
	stack := []*node{root}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{name: t.Name, attrs: t.Attr}
			p := stack[len(stack)-1]
			p.children = append(p.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			cur := stack[len(stack)-1]
			cur.text += string(t)
		}
	}
	if len(root.children) == 0 {
		return nil, errors.New("empty document")
	}
	return root.children[0], nil
}

// child returns the first direct child with the local name, or nil.
func (n *node) child(local string) *node {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if c.name.Local == local {
			return c
		}
	}
	return nil
}

// find returns the first element with the local name, depth first,
// or nil. n itself is not a match.
func (n *node) find(local string) *node {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if c.name.Local == local {
			return c
		}
		if f := c.find(local); f != nil {
			return f
		}
	}
	return nil
}

// value returns the trimmed text of the element, or "" for nil.
func (n *node) value() string {
	if n == nil {
		return ""
	}
	return strings.TrimSpace(n.text)
}

// attr returns the value of the attribute with the local name.
func (n *node) attr(local string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// envelope is a parsed SOAP request.
type envelope struct {
	header *node
	op     *node // first element of the Body
}

func parseEnvelope(b []byte) (*envelope, error) {
	root, err := parseXML(b)
	if err != nil {
		return nil, err
	}
	if root.name.Local != "Envelope" {
		return nil, errors.New("not a SOAP envelope")
	}
	body := root.child("Body")
	if body == nil || len(body.children) == 0 {
		return nil, errors.New("SOAP body is empty")
	}
	return &envelope{header: root.child("Header"), op: body.children[0]}, nil
}

// esc returns s escaped for XML text and attribute values.
func esc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

const envelopeOpen = `<?xml version="1.0" encoding="UTF-8"?>` +
	`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"` +
	` xmlns:tt="http://www.onvif.org/ver10/schema"` +
	` xmlns:tds="` + nsDevice + `"` +
	` xmlns:trt="` + nsMedia + `"` +
	` xmlns:tr2="` + nsMedia2 + `"` +
	` xmlns:tptz="` + nsPTZ + `"` +
	` xmlns:tmd="` + nsIO + `"` +
	` xmlns:ter="http://www.onvif.org/ver10/error">` +
	`<s:Body>`

const envelopeClose = `</s:Body></s:Envelope>`

// soapFault is an error that goes back to the client as a SOAP fault.
type soapFault struct {
	status  int
	code    string // s:Sender or s:Receiver
	subcode string // for example ter:ActionNotSupported
	reason  string
}

func (f *soapFault) Error() string { return f.reason }

func faultNotAuthorized() *soapFault {
	return &soapFault{http.StatusUnauthorized, "s:Sender", "ter:NotAuthorized", "sender not authorized"}
}

func faultNotSupported(op string) *soapFault {
	return &soapFault{http.StatusInternalServerError, "s:Receiver", "ter:ActionNotSupported", op + " is not supported"}
}

func faultInvalidArg(reason string) *soapFault {
	return &soapFault{http.StatusBadRequest, "s:Sender", "ter:InvalidArgVal", reason}
}

func faultAction(reason string) *soapFault {
	return &soapFault{http.StatusInternalServerError, "s:Receiver", "ter:Action", reason}
}

func writeSOAP(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, envelopeOpen+body+envelopeClose)
}

func writeFault(w http.ResponseWriter, f *soapFault) {
	writeSOAP(w, f.status, `<s:Fault><s:Code><s:Value>`+f.code+`</s:Value>`+
		`<s:Subcode><s:Value>`+f.subcode+`</s:Value></s:Subcode></s:Code>`+
		`<s:Reason><s:Text xml:lang="en">`+esc(f.reason)+`</s:Text></s:Reason></s:Fault>`)
}

// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awsapi

import (
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/http/httputil"
	"net/url"
)

// The query protocol (RDS, ElastiCache, STS, ...): a form with Action and
// Version, answered with <ActionResponse><ActionResult>, or an ErrorResponse.

// writeQueryResult writes a query protocol response: result is the
// <ActionResult> element's content, marshaled as its fields name it.
func writeQueryResult(w http.ResponseWriter, xmlns, action string, result any) {
	type metadata struct {
		RequestID string `xml:"RequestId"`
	}
	resp := struct {
		XMLName  xml.Name
		Xmlns    string `xml:"xmlns,attr"`
		Result   any
		Metadata metadata `xml:"ResponseMetadata"`
	}{
		XMLName:  xml.Name{Local: action + "Response"},
		Xmlns:    xmlns,
		Result:   wrapped{name: action + "Result", v: result},
		Metadata: metadata{RequestID: requestID()},
	}
	writeXML(w, http.StatusOK, resp)
}

// wrapped marshals v under another element name.
type wrapped struct {
	v    any
	name string
}

// MarshalXML implements xml.Marshaler.
func (x wrapped) MarshalXML(e *xml.Encoder, _ xml.StartElement) error {
	return e.EncodeElement(x.v, xml.StartElement{Name: xml.Name{Local: x.name}})
}

// writeQueryError writes a query protocol error. A 4xx is the caller's
// fault (Sender), anything else the service's (Receiver).
func writeQueryError(w http.ResponseWriter, xmlns string, status int, code, message string) {
	type detail struct {
		Type    string
		Code    string
		Message string
	}
	typ := "Receiver"
	if status < 500 {
		typ = "Sender"
	}
	resp := struct {
		XMLName   xml.Name `xml:"ErrorResponse"`
		Xmlns     string   `xml:"xmlns,attr,omitempty"`
		Error     detail
		RequestID string `xml:"RequestId"`
	}{Xmlns: xmlns, Error: detail{typ, code, message}, RequestID: requestID()}
	writeXML(w, status, resp)
}

func writeXML(w http.ResponseWriter, status int, v any) {
	b, err := xml.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(status)
	write(w, append([]byte(xml.Header), b...))
}

// write sends a response body. A failed write is the client gone, which
// nothing here can answer.
func write(w http.ResponseWriter, b []byte) {
	if _, err := w.Write(b); err != nil {
		return
	}
}

// The REST-JSON protocol (MSK, ...): a resource path and method, answered
// with a JSON body, or an error named by X-Amzn-ErrorType.

// writeJSON writes a REST-JSON response.
func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Amzn-Requestid", requestID())
	w.WriteHeader(status)
	write(w, b)
}

// writeJSONError writes a REST-JSON error: its code in X-Amzn-ErrorType, its
// message in the body, under the key both spellings the SDKs read.
func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("X-Amzn-Errortype", code)
	writeJSON(w, status, map[string]string{"message": message, "__type": code})
}

// Relay is a service answered by a server of its own: the request goes to
// target unchanged, Host included, since the signature covers it and the
// server verifies it as AWS would.
func Relay(target *url.URL) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
			// A relay adds no X-Forwarded-*: they are not signed, and
			// SeaweedFS reads X-Forwarded-Host as the host it verifies.
		},
		FlushInterval: -1, // stream S3's bodies as they come
	}
}

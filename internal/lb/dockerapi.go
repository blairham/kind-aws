// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
)

// dockerAPI is the few Docker Engine API calls the controller makes, over
// the engine's unix socket (the controller's image has no docker CLI).
type dockerAPI struct {
	http *http.Client
}

func newDockerAPI(socket string) *dockerAPI {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	return &dockerAPI{http: &http.Client{Transport: tr}}
}

type containerSummary struct {
	Labels map[string]string `json:"Labels"`
	ID     string            `json:"Id"`
	State  string            `json:"State"`
	Names  []string          `json:"Names"`
}

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type createRequest struct {
	Labels       map[string]string   `json:"Labels"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts"`
	HostConfig   hostConfig          `json:"HostConfig"`
	Image        string              `json:"Image"`
	Cmd          []string            `json:"Cmd"`
}

type hostConfig struct {
	PortBindings  map[string][]portBinding `json:"PortBindings"`
	RestartPolicy map[string]string        `json:"RestartPolicy"`
	NetworkMode   string                   `json:"NetworkMode"`
}

func (d *dockerAPI) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	err = decode(resp, method, path, out)
	if cerr := resp.Body.Close(); cerr != nil && err == nil {
		err = cerr
	}
	return err
}

// decode reads a response: the engine's message on failure, else out.
func decode(resp *http.Response, method, path string, out any) error {
	if resp.StatusCode >= 300 {
		msg, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if err != nil {
			return fmt.Errorf("docker %s %s: %s", method, path, resp.Status)
		}
		return fmt.Errorf("docker %s %s: %s: %s", method, path, resp.Status, bytes.TrimSpace(msg))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// list returns every container (running or not) with label.
func (d *dockerAPI) list(ctx context.Context, label string) ([]containerSummary, error) {
	f, err := json.Marshal(map[string][]string{"label": {label}})
	if err != nil {
		return nil, err
	}
	var out []containerSummary
	err = d.do(ctx, http.MethodGet, "/containers/json?all=1&filters="+url.QueryEscape(string(f)), nil, &out)
	return out, err
}

func (d *dockerAPI) create(ctx context.Context, name string, req createRequest) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	if err := d.do(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), req, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func (d *dockerAPI) start(ctx context.Context, id string) error {
	return d.do(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil)
}

func (d *dockerAPI) remove(ctx context.Context, id string) error {
	return d.do(ctx, http.MethodDelete, "/containers/"+id+"?force=1", nil, nil)
}

package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
)

var (
	uuidRe = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)
	nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	hostRe = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)
)

// ParseVLESS accepts only vless:// links with type=tcp and security=reality.
func ParseVLESS(link string) (*VLESS, error) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "vless" {
		return nil, errors.New("not a vless:// link")
	}
	q := u.Query()
	v := &VLESS{
		Name:      u.Fragment,
		Server:    u.Hostname(),
		UUID:      u.User.Username(),
		Flow:      q.Get("flow"),
		SNI:       q.Get("sni"),
		FP:        q.Get("fp"),
		PublicKey: q.Get("pbk"),
		ShortID:   q.Get("sid"),
	}
	v.Port, _ = strconv.Atoi(u.Port())
	if v.Name == "" {
		v.Name = "vless"
	}
	switch {
	case !nameRe.MatchString(v.Name):
		return nil, errors.New("invalid profile name")
	case !uuidRe.MatchString(v.UUID):
		return nil, errors.New("invalid UUID")
	case !hostRe.MatchString(v.Server):
		return nil, errors.New("invalid server host")
	case v.Port < 1 || v.Port > 65535:
		return nil, errors.New("invalid port")
	case q.Get("type") != "" && q.Get("type") != "tcp":
		return nil, fmt.Errorf("unsupported transport %q (only tcp)", q.Get("type"))
	case q.Get("security") != "reality":
		return nil, fmt.Errorf("unsupported security %q (only reality)", q.Get("security"))
	case v.PublicKey == "" || v.SNI == "":
		return nil, errors.New("reality link needs pbk and sni")
	}
	return v, nil
}

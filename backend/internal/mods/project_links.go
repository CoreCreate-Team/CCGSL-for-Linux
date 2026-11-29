package mods

import (
	"net/url"
	"strings"
)

func projectURL(base string, segments ...string) string {
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "/\\") {
			return ""
		}
		base += "/" + url.PathEscape(segment)
	}
	return base
}

func modrinthProjectURL(slug, id string) string {
	if link := projectURL("https://modrinth.com", "project", slug); link != "" {
		return link
	}
	return projectURL("https://modrinth.com", "project", id)
}

func curseForgeProjectURL(rawURL, slug string, plugin bool) string {
	category := "mc-mods"
	if plugin {
		category = "bukkit-plugins"
	}
	fallback := projectURL("https://www.curseforge.com", "minecraft", category, slug)
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" || u.User != nil {
		return fallback
	}
	pathPrefix := "/minecraft/" + category + "/"
	switch u.Host {
	case "www.curseforge.com", "curseforge.com":
	case "dev.bukkit.org":
		if !plugin {
			return fallback
		}
		pathPrefix = "/projects/"
	default:
		return fallback
	}
	pathSlug, ok := strings.CutPrefix(strings.TrimSuffix(u.Path, "/"), pathPrefix)
	if ok {
		if link := projectURL("https://"+u.Host+strings.TrimSuffix(pathPrefix, "/"), pathSlug); link != "" {
			return link
		}
	}
	return fallback
}

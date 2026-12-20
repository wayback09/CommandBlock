package generator

import (
	"strings"
)

func templateVars(slug, name, platform, mcVersion, loaderVersion, apiVersion, apiMinor, javaVersion, nextMC string) map[string]string {
	return map[string]string{
		"{{SLUG}}":          slug,
		"{{NAME}}":          name,
		"{{NAME_YAML}}":     yamlSingleQuote(name),
		"{{NAME_JSON}}":     jsonEscape(name),
		"{{PACKAGE}}":       "dev.commandblock.generated",
		"{{CLASS}}":         className(slug, platform),
		"{{JAVA}}":          javaVersion,
		"{{API_VERSION}}":   apiVersion,
		"{{API_MINOR}}":     apiMinor,
		"{{MC}}":            mcVersion,
		"{{NEXT_MC}}":       nextMC,
		"{{LOADER}}":        loaderVersion,
		"{{NEOFORGE}}":      loaderVersion,
		"{{NEOFORGE_MAJOR}}": neoForgeMajor(loaderVersion),
	}
}

func applyTemplate(s string, vars map[string]string) string {
	oldnew := make([]string, 0, len(vars)*2)
	for k, v := range vars {
		oldnew = append(oldnew, k, v)
	}
	return strings.NewReplacer(oldnew...).Replace(s)
}

func yamlSingleQuote(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func jsonEscape(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}

func className(slug, platform string) string {
	var b strings.Builder
	for _, part := range strings.Split(slug, "-") {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]))
		if len(part) > 1 {
			b.WriteString(part[1:])
		}
	}
	base := b.String()
	if platform == "paper" {
		return base + "Plugin"
	}
	return base + "Mod"
}

func neoForgeMajor(loaderVersion string) string {
	parts := strings.Split(loaderVersion, ".")
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return loaderVersion
}

type templateFile struct {
	Rel string
	Raw string
}

var paperPluginYML = `name: {{NAME_YAML}}
version: '1.0.0'
main: {{PACKAGE}}.{{CLASS}}
api-version: '{{API_MINOR}}'
description: {{NAME_YAML}}
`

var paperMainJava = `package {{PACKAGE}};

import org.bukkit.plugin.java.JavaPlugin;

public final class {{CLASS}} extends JavaPlugin {
    @Override
    public void onEnable() {
        getLogger().info("{{NAME}} enabled.");
    }

    @Override
    public void onDisable() {
        getLogger().info("{{NAME}} disabled.");
    }
}
`

var paperBuildGradle = `plugins {
    id 'java'
}

group = 'dev.commandblock.generated'
version = '1.0.0'

repositories {
    mavenCentral()
    maven { url = 'https://repo.papermc.io/repository/maven-public/' }
}

dependencies {
    compileOnly 'io.papermc.paper:paper-api:{{API_VERSION}}'
}

java {
    sourceCompatibility = JavaVersion.VERSION_1_{{JAVA_SHORT}}
    targetCompatibility = JavaVersion.VERSION_1_{{JAVA_SHORT}}
}

tasks.withType(JavaCompile).configureEach {
    options.encoding = 'UTF-8'
}

jar {
    archiveBaseName = '{{SLUG}}'
    archiveVersion = ''
}
`

var fabricBuildGradle = `plugins {
    id 'fabric-loom' version '{{LOOM}}'
}

version = '1.0.0'
group = 'dev.commandblock.generated'

base {
    archivesName = '{{SLUG}}'
}

repositories {
    mavenCentral()
}

dependencies {
    minecraft "com.mojang:minecraft:{{MC}}"
    mappings loom.officialMojangMappings()
    modImplementation "net.fabricmc:fabric-loader:{{LOADER}}"
}

java {
    sourceCompatibility = JavaVersion.VERSION_1_{{JAVA_SHORT}}
    targetCompatibility = JavaVersion.VERSION_1_{{JAVA_SHORT}}
}

tasks.withType(JavaCompile).configureEach {
    options.encoding = 'UTF-8'
}
`

var fabricSettingsGradle = `pluginManagement {
    repositories {
        maven { url = 'https://maven.fabricmc.net/' }
        gradlePluginPortal()
    }
}

rootProject.name = '{{SLUG}}'
`

var fabricModJSON = `{
  "schemaVersion": 1,
  "id": "{{SLUG}}",
  "version": "1.0.0",
  "name": "{{NAME_JSON}}",
  "environment": "*",
  "entrypoints": {
    "main": [
      "{{PACKAGE}}.{{CLASS}}"
    ]
  },
  "depends": {
    "fabricloader": ">=0.15.0",
    "minecraft": "{{MC}}"
  }
}
`

var fabricMainJava = `package {{PACKAGE}};

import net.fabricmc.api.ModInitializer;

public final class {{CLASS}} implements ModInitializer {
    public static final String MOD_ID = "{{SLUG}}";

    @Override
    public void onInitialize() {
    }
}
`

var neoforgeSettingsGradle = `pluginManagement {
    repositories {
        maven { url = 'https://maven.neoforged.net/releases' }
        gradlePluginPortal()
    }
}

rootProject.name = '{{SLUG}}'
`

var neoforgeBuildGradle = `plugins {
    id 'java-library'
    id 'net.neoforged.gradle.userdev' version '{{MDK}}'
}

version = '1.0.0'
group = 'dev.commandblock.generated'

base {
    archivesName = '{{SLUG}}'
}

java.toolchain.languageVersion = JavaLanguageVersion.of({{JAVA}})

repositories {
    mavenCentral()
}

dependencies {
    implementation 'net.neoforged:neoforge:{{NEOFORGE}}'
}

tasks.withType(JavaCompile).configureEach {
    options.encoding = 'UTF-8'
}
`

var neoforgeModsTOML = `modLoader="javafml"
loaderVersion="[4,)"
license="All rights reserved"
[[mods]]
modId="{{SLUG}}"
version="1.0.0"
displayName="{{NAME}}"
authors="CommandBlock"
description="Generated by CommandBlock for this server."

[[dependencies.{{SLUG}}]]
modId="neoforge"
type="required"
versionRange="[{{NEOFORGE_MAJOR}},)"
ordering="NONE"
side="BOTH"

[[dependencies.{{SLUG}}]]
modId="minecraft"
type="required"
versionRange="[{{MC}},{{NEXT_MC}})"
ordering="NONE"
side="BOTH"
`

var neoforgeMainJava = `package {{PACKAGE}};

import net.neoforged.fml.common.Mod;

@Mod("{{SLUG}}")
public final class {{CLASS}} {
    public {{CLASS}}() {
    }
}
`

var paperSettingsGradle = `rootProject.name = '{{SLUG}}'
`

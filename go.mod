module github.com/Vaspyyy/prism

go 1.26.0

retract v0.6.3 // tagged on the wrong commit: the same code as v0.6.2, without outline.Read; use v0.6.4

require (
	github.com/fsnotify/fsnotify v1.10.1
	github.com/hajimehoshi/go-mp3 v0.3.4
	github.com/jfreymuth/oggvorbis v1.0.6
	github.com/rivo/uniseg v0.4.7
	golang.org/x/image v0.48.0
	golang.org/x/sys v0.50.0
	golang.org/x/term v0.48.0
)

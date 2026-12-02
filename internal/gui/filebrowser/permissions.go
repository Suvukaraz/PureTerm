package filebrowser

import (
	"fmt"
	"strconv"
	"strings"

	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"

	"github.com/Suvukaraz/PureTerm/internal/gui/gtk"
)

// ---- permissions ----------------------------------------------------------------------

// perms is SftpPermissionsDialog's state: nine bits, the octal
// text, recursion and its scope.
type perms struct {
	bits      [9]widget.Bool // owner rwx, group rwx, others rwx
	octal     widget.Editor
	recursive widget.Bool
	scope     widget.Enum
}

func (pm *perms) set(mode uint32) {
	for i := range pm.bits {
		pm.bits[i].Value = mode&(1<<(8-i)) != 0
	}
	pm.octal.SingleLine = true
	pm.octal.SetText(fmt.Sprintf("0%o", pm.mode()))
}

func (pm *perms) mode() uint32 {
	var m uint32
	for i := range pm.bits {
		if pm.bits[i].Value {
			m |= 1 << (8 - i)
		}
	}
	return m
}

func (p *Panel) openPerms(paths []string, st State) {
	if len(paths) == 0 {
		return
	}
	mode := uint32(0o755)
	for _, e := range st.Entries {
		if e.Path == paths[0] {
			mode = e.Mode
		}
	}
	p.paths = paths
	p.perm.set(mode & 0o777)
	p.perm.recursive.Value = false
	p.perm.scope.Value = "all"
	title := fmt.Sprintf("Change Permissions for %d items", len(paths))
	if len(paths) == 1 {
		title = "Change Permissions: " + BaseName(paths[0])
	}
	p.dlg = "perms"
	p.dlgBox = gtk.Dialog{Title: title, Width: 400, Closable: true}
}

func (p *Panel) permsDialog(gtx layout.Context, th *gtk.Theme) {
	pm := &p.perm
	for i := range pm.bits {
		if pm.bits[i].Update(gtx) {
			pm.octal.SetText(fmt.Sprintf("0%o", pm.mode()))
		}
	}
	for {
		ev, ok := pm.octal.Update(gtx)
		if !ok {
			break
		}
		if _, ok := ev.(widget.ChangeEvent); ok {
			if v, err := strconv.ParseUint(strings.TrimSpace(pm.octal.Text()), 8, 32); err == nil {
				for i := range pm.bits {
					pm.bits[i].Value = v&(1<<(8-i)) != 0
				}
			}
		}
	}
	if p.cancel.Clicked(gtx) || p.dlgBox.CloseRequested() {
		p.dlg = ""
		return
	}
	if p.ok.Clicked(gtx) {
		if v, err := strconv.ParseUint(strings.TrimSpace(pm.octal.Text()), 8, 32); err == nil {
			p.B.Chmod(p.paths, uint32(v), pm.recursive.Value, pm.scope.Value)
			p.dlg = ""
			return
		}
	}
	pal := th.Pal
	p.dlgBox.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		cell := func(w unit.Dp, wd layout.Widget) layout.FlexChild {
			return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				px := gtx.Dp(w)
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = px, px
				d := layout.Center.Layout(gtx, wd)
				d.Size.X = px
				return d
			})
		}
		head := func(s string) layout.Widget {
			return gtk.Text{S: s, Size: 13, Weight: font.SemiBold, Color: pal.FgColor}.Widget(th)
		}
		rowW := func(label string, base int) layout.FlexChild {
			return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: 4, Bottom: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						cell(80, gtk.Text{S: label, Size: 13, Weight: font.Bold, Color: pal.FgColor}.Widget(th)),
						cell(80, func(gtx layout.Context) layout.Dimensions { return th.CheckButton(gtx, &pm.bits[base], "", false) }),
						cell(80, func(gtx layout.Context) layout.Dimensions { return th.CheckButton(gtx, &pm.bits[base+1], "", false) }),
						cell(80, func(gtx layout.Context) layout.Dimensions { return th.CheckButton(gtx, &pm.bits[base+2], "", false) }),
					)
				})
			})
		}
		kids := []layout.FlexChild{
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{}.Layout(gtx, cell(80, head("")), cell(80, head("Read")), cell(80, head("Write")), cell(80, head("Execute")))
			}),
			rowW("Owner", 0), rowW("Group", 3), rowW("Others", 6),
			layout.Rigid(layout.Spacer{Height: 12}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(gtk.Text{S: "Octal: ", Size: 13, Color: pal.FgColor}.Widget(th)),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return gtk.Entry{Width: 80, Mono: true}.Layout(gtx, th, &pm.octal)
					}),
				)
			}),
			layout.Rigid(layout.Spacer{Height: 12}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions { return gtk.HLine(gtx, pal.BorderColor) }),
			layout.Rigid(layout.Spacer{Height: 12}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.CheckButton(gtx, &pm.recursive, "Apply recursively", false)
			}),
		}
		if pm.recursive.Value {
			kids = append(kids, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Left: 24, Top: 6}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.RadioGroup(gtx, &pm.scope, []gtk.RadioOption{
						{Value: "all", Label: "Files and folders"}, {Value: "dirs", Label: "Folders only"}, {Value: "files", Label: "Files only"},
					}, true, false)
				})
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	},
		func(gtx layout.Context) layout.Dimensions {
			return gtk.Button{Label: "Cancel"}.Layout(gtx, th, &p.cancel)
		},
		func(gtx layout.Context) layout.Dimensions {
			return gtk.Button{Label: "Apply", Default: true}.Layout(gtx, th, &p.ok)
		},
	)
}

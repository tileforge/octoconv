"""Generate real STEP fixtures inside the running CAD worker."""

from pathlib import Path

from OCP.BRepAlgoAPI import BRepAlgoAPI_Cut
from OCP.BRepBuilderAPI import BRepBuilderAPI_Transform
from OCP.BRepPrimAPI import BRepPrimAPI_MakeBox, BRepPrimAPI_MakeCylinder
from OCP.STEPControl import STEPControl_AsIs, STEPControl_Writer
from OCP.gp import gp_Ax1, gp_Ax2, gp_Dir, gp_Pnt, gp_Trsf, gp_Vec

directory = Path("/tmp/solids")
directory.mkdir()
box = BRepPrimAPI_MakeBox(40., 20., 10.).Shape()
axis = gp_Ax2(gp_Pnt(8, 6, -1), gp_Dir(0, 0, 1))
drilled = BRepAlgoAPI_Cut(box, BRepPrimAPI_MakeCylinder(axis, 2., 12.).Shape()).Shape()
rigid, scale = gp_Trsf(), gp_Trsf()
rigid.SetRotation(gp_Ax1(gp_Pnt(), gp_Dir(1, 2, 3)), 0.72)
rigid.SetTranslationPart(gp_Vec(350, -150, 123))
scale.SetScale(gp_Pnt(), 2.)
for name, solid in [("box", box), ("drilled", drilled),
                    ("rotated", BRepBuilderAPI_Transform(drilled, rigid, True).Shape()),
                    ("scaled", BRepBuilderAPI_Transform(drilled, scale, True).Shape())]:
    writer = STEPControl_Writer()
    writer.Transfer(solid, STEPControl_AsIs)
    writer.Write(str(directory / (name + ".step")))

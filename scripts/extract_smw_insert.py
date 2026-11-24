#!/usr/bin/env python3
"""Reproduce dimensional metadata from locally cached SMW insert/vise STEP files.
Usage: extract_smw_insert.py INSERT.step VISE.step OUTPUT.json
No vendor solids or meshes are written into the repository.
"""
import hashlib,json,re,sys
from pathlib import Path
from extract_smw_geometry import refs,xyz,vertices,transform,cylinder,mm
INSERT='d2a726de0b14cfc940cb63335b27f71860cb37855bd1ff6c12cd0466762da6eb'
VISE='e5948ffd5300e7cf046174121026d0d1127014cd4271d0f0f0a66965b71502a0'
def read(path,digest):
 b=Path(path).read_bytes();assert hashlib.sha256(b).hexdigest()==digest
 s=b.decode();assert "'inch'" in s or "'INCH'" in s
 return {int(i):v for i,v in re.findall(r'#(\d+)\s*=\s*(.*?);',s,re.S)}
def extract(insert,vise):
 e=read(insert,INSERT);v=read(vise,VISE);pts=[mm(p) for p in vertices(e,106)]
 lo=[min(p[i] for p in pts) for i in range(3)];hi=[max(p[i] for p in pts) for i in range(3)]
 fixed=[mm(transform(v,4990,cylinder(v,n)[0])) for n in [384,385,383,386]]
 for p in fixed:p[1]=round(p[1]+39.3256,6)
 assert [p[0] for p in fixed]==[-38.1,-12.7,12.7,38.1]
 assert all(p[1]==8.255 for p in fixed)
 # Horizontal floor face #4363 in the top jaw, transformed into the fixed ledge frame.
 axis=refs(v[refs(v[4363])[0]]);floor=mm(transform(v,4990,xyz(v,axis[0])))[2]
 top=round(floor+hi[2]-lo[2],6);inset=round(fixed[0][1]+lo[1],6)
 assert floor==20.828 and top==29.5275 and inset==1.905
 return {'id':'smw-smooth-m5-s1822-rev1','source':{'url':'https://saundersmachineworks.com/cdn/shop/files/S1822_Gen3_Smooth_Insert_Bar.step?v=2793658279025027333','sha256':INSERT,'revision':'S1822 Rev 1; CAD 2024-01-24'},'product_url':'https://saundersmachineworks.com/products/smooth-jaw-insert-for-modular-vise','drawing_url':'https://saundersmachineworks.com/cdn/shop/files/S1822_Gen3_Smooth_Jaw_Insert_Drawing.pdf?v=15732618098941238702','size_mm':[round(hi[i]-lo[i],6) for i in range(3)],'source_min':lo,'source_max':hi,'fixed_offset_mm':[0,8.255,top],'contact_inset_mm':inset,'support_height_mm':25.4,'top_height_mm':top,'contact_height_mm':round(top-25.4,6),'mount_centers_x_mm':[-38.1,-12.7,12.7,38.1],'notes':['Nominal dimensions extracted from the pinned insert and Gen3 Hobby vise CAD. Insert body #106; vise M5 axes #383–386; slot floor #4363.','Matching four M5 axes locate the bar at Y=8.255 in the fixed ledge frame; the adjustable bar is mirrored through its local Y=0.','Slot floor 20.828 + bar height 8.6995 gives top 29.5275 mm, consistent with published 4.13 mm clamping height above 25.4 mm built-in parallels.','Nominal assembly inferred from matching geometry; installed seating, fasteners and physical clamping remain unverified.']}
if __name__=='__main__':Path(sys.argv[3]).write_text(json.dumps(extract(*sys.argv[1:3]),indent=2)+'\n')

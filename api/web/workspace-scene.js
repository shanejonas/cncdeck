import * as THREE from './vendor/three.module.js';
import {OrbitControls} from './vendor/OrbitControls.js';

export function createScene(host, fixtures) {
  let renderer;
  try { renderer=new THREE.WebGLRenderer({antialias:true,alpha:false,preserveDrawingBuffer:true}); }
  catch { host.insertAdjacentHTML('afterbegin','<p class="ws-canvas-fallback">WebGL 2 is unavailable. Setup fields and dimension tables remain available.</p>'); return {update(){},view(){},dispose(){},plan(){},measurement(){},preflight(){},drawToolpath(){},setSpindlePosition(){},showModel(){throw new Error('CAD viewing requires WebGL 2. Original model remains cached.')}}; }
  renderer.setPixelRatio(Math.min(window.devicePixelRatio,2));renderer.setClearColor(0x101012);
  renderer.outputColorSpace=THREE.SRGBColorSpace;host.prepend(renderer.domElement);
  const scene=new THREE.Scene();
  scene.add(new THREE.HemisphereLight(0xefede9,0x353539,2.2));
  const light=new THREE.DirectionalLight(0xffffff,3.1);light.position.set(100,-140,400);scene.add(light);
  const fill=new THREE.DirectionalLight(0x8baec6,1.4);fill.position.set(400,350,240);scene.add(fill);
  const world=new THREE.Group();scene.add(world);
  let camera,controls,setup,currentView='perspective',planGroup=new THREE.Group(),modelGroup=null,fitGroup=new THREE.Group(),programGroup=new THREE.Group(),spindleGroup=new THREE.Group(),plateModel=null,viseModel=null,insertModel=null,holeCallback=null,mountStatuses=[],pointerStart=null;
  let spindleRig=null,lastSpindlePos=null,lastSpindleState=null;
  scene.add(planGroup);
  scene.add(fitGroup,programGroup,spindleGroup);
  const holeGroup=new THREE.Group();scene.add(holeGroup);
  const target=new THREE.Vector3(153,111,20);
  const labelLayer=document.createElement('div');labelLayer.className='ws-jaw-labels';host.append(labelLayer);
  let jawLabels=[];
  function positionLabels(){
    const occupied=[];
    for(const {element,position} of jawLabels){
      const p=position.clone().project(camera);
      element.hidden=!!modelGroup||p.z < -1||p.z > 1||Math.abs(p.x)>1||Math.abs(p.y)>1;
      if(element.hidden)continue;
      const x=(p.x+1)*host.clientWidth/2;let y=(1-p.y)*host.clientHeight/2;
      for(const previous of occupied)if(Math.abs(x-previous.x)<140&&Math.abs(y-previous.y)<30)y=previous.y-32;
      occupied.push({x,y});element.style.left=x+'px';element.style.top=y+'px';
    }
  }
  const render=()=>{renderer.render(scene,camera);positionLabels()};
  function resize(){const w=host.clientWidth,h=host.clientHeight;renderer.setSize(w,h);if(camera?.isPerspectiveCamera){camera.aspect=w/h;camera.updateProjectionMatrix()}else if(camera){const span=Math.max(190,((setup?.plate.size[0]||306)+60)/2/(w/h));host.dataset.viewHeightMm=String(span*2);camera.left=-span*w/h;camera.right=span*w/h;camera.top=span;camera.bottom=-span;camera.updateProjectionMatrix()}if(camera)render()}
  function view(name){currentView=name;controls?.dispose();const w=host.clientWidth,h=host.clientHeight;
    if(name==='perspective'){camera=new THREE.PerspectiveCamera(38,w/h,1,3000);camera.up.set(0,0,1);camera.position.copy(target).add(new THREE.Vector3(285,-340,300).normalize().multiplyScalar(Math.max(535,(Math.hypot(setup?.plate.size[0]||306,setup?.plate.size[1]||222)+80)/(2*Math.tan(19*Math.PI/180)*(w/h)))))}
    else {camera=new THREE.OrthographicCamera(-200*w/h,200*w/h,200,-200,1,3000);camera.up.set(0,name==='top'?1:0,name==='top'?0:1);camera.position.copy(target).add(name==='top'?new THREE.Vector3(0,0,700):name==='front'?new THREE.Vector3(0,-700,0):new THREE.Vector3(700,0,0))}
    camera.lookAt(target);controls=new OrbitControls(camera,renderer.domElement);controls.target.copy(target);controls.enableRotate=name==='perspective';controls.minDistance=100;controls.maxDistance=1500;controls.maxPolarAngle=name==='perspective'?Math.PI*.49:Math.PI;controls.addEventListener('change',render);controls.update();resize();host.dataset.view=name;
  }
  function disposeObject(obj){obj.traverse(o=>{o.geometry?.dispose();if(o.material){for(const m of Array.isArray(o.material)?o.material:[o.material]){m.map?.dispose();m.dispose()}}})}
  function clear(group){for(const o of [...group.children]){disposeObject(o);group.remove(o)}}
  const mat=(color,metalness=.35,roughness=.55)=>new THREE.MeshStandardMaterial({color,metalness,roughness});
  function edges(mesh,color=0x787879){const e=new THREE.LineSegments(new THREE.EdgesGeometry(mesh.geometry,30),new THREE.LineBasicMaterial({color,transparent:true,opacity:.45}));mesh.add(e)}
  function box(group,size,pos,color,edge=true){const m=new THREE.Mesh(new THREE.BoxGeometry(...size),mat(color));m.position.set(...pos);group.add(m);if(edge)edges(m);return m}
  function line(group,points,color,opacity=1){const l=new THREE.Line(new THREE.BufferGeometry().setFromPoints(points.map(p=>new THREE.Vector3(...p))),new THREE.LineBasicMaterial({color,transparent:opacity<1,opacity}));group.add(l);return l}
  function text(group,label,pos,color='#c7c2bb',size=7){const canvas=document.createElement('canvas');canvas.height=96;const c=canvas.getContext('2d');c.font='36px monospace';canvas.width=Math.max(192,Math.ceil(c.measureText(label).width)+32);c.font='36px monospace';c.textAlign='center';c.textBaseline='middle';c.fillStyle=color;c.fillText(label,canvas.width/2,48);const texture=new THREE.CanvasTexture(canvas);const sprite=new THREE.Sprite(new THREE.SpriteMaterial({map:texture,depthTest:false,transparent:true}));sprite.position.set(...pos);sprite.scale.set(size*canvas.width/canvas.height,size,1);group.add(sprite)}
  function screw(group,x,y,z,r=3){const geo=new THREE.CylinderGeometry(r,r,2,6);geo.rotateX(Math.PI/2);const m=new THREE.Mesh(geo,mat(0x29292c,.7));m.position.set(x,y,z);group.add(m)}
  function axes(group,origin,length=25){const colors=[0xdc826c,0x75c89a,0x79aee0];['X','Y','Z'].forEach((a,i)=>{const end=[...origin];end[i]+=length;line(group,[origin,end],colors[i]);text(group,a,end,'#cad9d0',12)})}
  function drawVise(v){const j=v.jaws;if(!j)return;fixtures.components.forEach((p,i)=>{const kind=i<2?'fixed':'adjustable',mount=j[kind],g=new THREE.Group();g.position.set(...mount.pose.position);g.rotation.z=mount.pose.yaw_degrees*Math.PI/180;world.add(g);const shift=i<2?-fixtures.components[1].min[1]:-fixtures.components[3].max[1],m=viseModel?.meshes[i];if(m){const geo=new THREE.BufferGeometry();geo.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));geo.setIndex(m.indices);geo.computeVertexNormals();const mesh=new THREE.Mesh(geo,mat(kind==='fixed'?(i%2?0xd3a37b:0xb76a32):(i%2?0xa9bbc8:0x728fa7)));mesh.position.y=shift;g.add(mesh)}else if(i%2&&j.insert_profile){const c=fixtures.smooth_insert,sign=kind==='fixed'?1:-1,depth=p.max[1]-p.min[1],width=p.max[0]-p.min[0],floor=c.top_height_mm-c.size_mm[2];box(g,[width,depth,floor-p.min[2]],[0,sign*depth/2,(floor+p.min[2])/2],kind==='fixed'?0xd3a37b:0xa9bbc8);box(g,[width,c.contact_inset_mm,c.support_height_mm-floor],[0,sign*c.contact_inset_mm/2,(floor+c.support_height_mm)/2],kind==='fixed'?0xd3a37b:0xa9bbc8);const rear=c.contact_inset_mm+c.size_mm[1];box(g,[width,depth-rear,p.max[2]-floor],[0,sign*(rear+depth)/2,(floor+p.max[2])/2],kind==='fixed'?0xd3a37b:0xa9bbc8)}else box(g,p.max.map((n,k)=>n-p.min[k]),p.min.map((n,k)=>(n+p.max[k])/2+(k===1?shift:0)),kind==='fixed'?(i%2?0xd3a37b:0xb76a32):(i%2?0xa9bbc8:0x728fa7));});
    if(j.insert_profile){const c=fixtures.smooth_insert;for(const kind of ['fixed','adjustable']){const mount=j[kind],group=new THREE.Group();group.position.set(...mount.pose.position);group.rotation.z=mount.pose.yaw_degrees*Math.PI/180;world.add(group);const bar=new THREE.Group();bar.position.set(0,(kind==='fixed'?1:-1)*c.fixed_offset_mm[1],c.top_height_mm);if(kind==='adjustable')bar.rotation.z=Math.PI;group.add(bar);if(insertModel){for(const m of insertModel.meshes){const geo=new THREE.BufferGeometry();geo.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));geo.setIndex(m.indices);geo.computeVertexNormals();bar.add(new THREE.Mesh(geo,mat(0x44484b,.7,.35)))}}else{box(bar,c.size_mm,[0,0,-c.size_mm[2]/2],0x44484b);for(const x of c.mount_centers_x_mm)screw(bar,x,0,-1,2.7)}}}
    for(const kind of ['fixed','adjustable']){
      const component=fixtures.components[kind==='fixed'?1:3],mount=j[kind],shift=kind==='fixed'?-component.min[1]:-component.max[1];
      const position=new THREE.Vector3(0,(component.min[1]+component.max[1])/2+shift,component.max[2]+8);
      position.applyAxisAngle(new THREE.Vector3(0,0,1),mount.pose.yaw_degrees*Math.PI/180).add(new THREE.Vector3(...mount.pose.position));
      const element=document.createElement('span');element.className='ws-jaw-label ws-jaw-'+kind;element.dataset.jawKind=kind;element.dataset.viseId=v.id;
      element.textContent=(setup.vises.length>1?v.id+' · ':'')+(kind==='fixed'?'Fixed jaw':'Adjustable jaw');labelLayer.append(element);jawLabels.push({element,position});
    }
    if(j.registration){const r=j.registration,g=new THREE.Group();g.position.set(...r.face.position);g.rotation.z=r.face.yaw_degrees*Math.PI/180;world.add(g);const z=j.reference.contact_height_mm,color=r.state==='simulated'?0x75dbed:0xff8480;line(g,[[-j.reference.sample_span_mm/2,0,z],[j.reference.sample_span_mm/2,0,z]],color);text(g,r.state==='simulated'?'SIMULATED FACE':'STALE FACE',[0,0,z+10],r.state==='simulated'?'#9cdef0':'#ff8480',10);}
  }
  function update(s){setup=s;labelLayer.replaceChildren();jawLabels=[];host.dataset.insertGeometry=s.vises.some(v=>v.jaws?.insert_profile)?(insertModel?'vendor-cad':'nominal-fallback'):'unspecified';host.dataset.plateGeometry=plateModel&&s.plate.visual.model_id?'vendor-cad':'simplified';clear(world);const [w,h,t]=s.plate.size;
    for(let x=-60;x<=w+60;x+=20)line(world,[[x,-60,-1],[x,h+60,-1]],0x343437,.55);
    for(let y=-60;y<=h+60;y+=20)line(world,[[-60,y,-1],[w+60,y,-1]],0x343437,.55);
    const shape=new THREE.Shape();shape.moveTo(0,0);shape.lineTo(w,0);shape.lineTo(w,h-20);shape.lineTo(w-20,h-20);shape.lineTo(w-20,h);shape.lineTo(0,h);shape.closePath();
    const plate=new THREE.Mesh(new THREE.ExtrudeGeometry(shape,{depth:t,bevelEnabled:false}),mat(0x84948f,.55,.48));world.add(plate);edges(plate);
    const holeGeo=new THREE.CircleGeometry(2.6,16);const pitch=s.plate.pitch_mm;
    const holes=fixtures.holes.map(h=>h.position.slice(0,2));
    const holeMesh=new THREE.InstancedMesh(holeGeo,mat(0x17231f,0,.9),holes.length);const matrix=new THREE.Matrix4();holes.forEach(([x,y],i)=>{matrix.makeTranslation(x,y,t+.05);holeMesh.setMatrixAt(i,matrix)});world.add(holeMesh);
    if(plateModel&&s.plate.visual.model_id){plate.visible=false;holeMesh.visible=false;const group=new THREE.Group();group.position.set(...s.plate.visual.offset);group.rotation.set(...s.plate.visual.rotation_degrees.map(v=>v*Math.PI/180));world.add(group);for(const m of plateModel.meshes){const geo=new THREE.BufferGeometry();geo.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));geo.setIndex(m.indices);geo.computeVertexNormals();group.add(new THREE.Mesh(geo,mat(0x9b9b99,.5,.5)))}}
    s.vises.forEach(drawVise);
    if(!s.stock.removed_for_setup){const stock=new THREE.Group();stock.position.set(...s.stock.pose.position);stock.rotation.z=s.stock.pose.yaw_degrees*Math.PI/180;world.add(stock);box(stock,s.stock.size,[0,0,s.stock.size[2]/2],0xc6a369);
    const [sx,sy,sz]=s.stock.size;
    line(stock,[[-sx/2,-sy/2-9,sz+1],[sx/2,-sy/2-9,sz+1]],0xd1b57e);text(stock,`${sx.toFixed(1)} mm`,[0,-sy/2-18,sz+1],'#e2c58d',18);
    text(stock,`${sy.toFixed(1)} mm`,[sx/2+23,0,sz],'#e2c58d',18);}
    const origin=new THREE.Group();origin.position.set(...s.work_origin.position);origin.position.z+=.3;origin.rotation.z=s.work_origin.yaw_degrees*Math.PI/180;world.add(origin);axes(origin,[0,0,0],24);text(world,'PLATE 0,0',[0,-17,0],'#aaa6a0',11);
    text(world,`${w} × ${h} mm · M6 / ${pitch} mm`,[w/2,-32,0],'#b2aca4',16);
    target.set(w/2,h/2,20);drawHoles();if(lastSpindlePos)setSpindlePosition(lastSpindlePos,lastSpindleState,false);render();
  }
  function spindleColorFor(machineState){
    if(machineState==='Idle')return 0x34d399;
    if(machineState==='Run')return 0xff8a36;
    if(machineState==='Alarm')return 0xff5c5c;
    if(machineState==='Tool')return 0x5ec2e8;
    return 0xedc46a;
  }
  function ensureSpindleRig(){
    if(spindleRig)return spindleRig;
    const root=new THREE.Group();
    const tipMat=new THREE.MeshStandardMaterial({color:0x34d399,emissive:0x34d399,emissiveIntensity:.45,transparent:true,opacity:.85,roughness:.3,metalness:.35});
    const tipGeo=new THREE.ConeGeometry(3.2,16,20);tipGeo.rotateX(-Math.PI/2);
    const tip=new THREE.Mesh(tipGeo,tipMat);tip.position.z=8;root.add(tip);
    const colletMat=new THREE.MeshStandardMaterial({color:0x4b4f56,emissive:0x34d399,emissiveIntensity:.14,transparent:true,opacity:.78,roughness:.38,metalness:.65});
    const colletGeo=new THREE.CylinderGeometry(7.5,5.5,14,16);colletGeo.rotateX(Math.PI/2);
    const collet=new THREE.Mesh(colletGeo,colletMat);collet.position.z=23;root.add(collet);
    const bodyMat=new THREE.MeshStandardMaterial({color:0x2b2d32,transparent:true,opacity:.58,roughness:.45,metalness:.55});
    const bodyGeo=new THREE.CylinderGeometry(13,13,28,24);bodyGeo.rotateX(Math.PI/2);
    const body=new THREE.Mesh(bodyGeo,bodyMat);body.position.z=44;root.add(body);
    const ringMat=new THREE.MeshBasicMaterial({color:0x34d399,transparent:true,opacity:.92});
    const ring=new THREE.Mesh(new THREE.TorusGeometry(13.2,.9,10,32),ringMat);ring.position.z=32;root.add(ring);
    const laserMat=new THREE.LineBasicMaterial({color:0x34d399,transparent:true,opacity:.78,depthTest:false});
    const laserGeo=new THREE.BufferGeometry().setFromPoints([new THREE.Vector3(0,0,0),new THREE.Vector3(0,0,-20)]);
    const laser=new THREE.Line(laserGeo,laserMat);root.add(laser);
    const reticle=new THREE.Group();
    const crossMat=new THREE.LineBasicMaterial({color:0x34d399,transparent:true,opacity:.85,depthTest:false});
    const crossGeo=new THREE.BufferGeometry().setFromPoints([
      new THREE.Vector3(-7,0,0),new THREE.Vector3(7,0,0),
      new THREE.Vector3(0,-7,0),new THREE.Vector3(0,7,0)
    ]);
    reticle.add(new THREE.LineSegments(crossGeo,crossMat));
    const reticleRingMat=new THREE.MeshBasicMaterial({color:0x34d399,transparent:true,opacity:.85,side:THREE.DoubleSide,depthTest:false});
    reticle.add(new THREE.Mesh(new THREE.RingGeometry(3.2,4.1,24),reticleRingMat));
    root.add(reticle);
    spindleGroup.add(root);
    spindleRig={root,tipMat,colletMat,ringMat,laser,laserMat,reticle,crossMat,reticleRingMat};
    return spindleRig;
  }
  function setSpindlePosition(plateVec3,machineState='Idle',shouldRender=true){
    if(!Array.isArray(plateVec3)||plateVec3.length<3||!plateVec3.every(Number.isFinite)){
      lastSpindlePos=null;lastSpindleState=null;
      if(spindleRig){spindleRig.root.visible=false}
      if(shouldRender&&camera)render();
      return;
    }
    lastSpindlePos=[plateVec3[0],plateVec3[1],plateVec3[2]];
    lastSpindleState=machineState;
    const rig=ensureSpindleRig();
    const hex=spindleColorFor(machineState);
    rig.root.visible=true;
    rig.root.position.set(plateVec3[0],plateVec3[1],plateVec3[2]);
    rig.tipMat.color.setHex(hex);rig.tipMat.emissive.setHex(hex);
    rig.colletMat.emissive.setHex(hex);
    rig.ringMat.color.setHex(hex);
    rig.laserMat.color.setHex(hex);
    rig.crossMat.color.setHex(hex);
    rig.reticleRingMat.color.setHex(hex);
    const plateTop=setup?.plate?.size?.[2]??17.8;
    const dropZ=plateTop-plateVec3[2];
    const pos=rig.laser.geometry.attributes.position;
    pos.setXYZ(0,0,0,0);
    pos.setXYZ(1,0,0,dropZ);
    pos.needsUpdate=true;
    rig.laser.geometry.computeBoundingSphere();
    rig.reticle.position.set(0,0,dropZ+.35);
    if(shouldRender&&camera)render();
  }
  function addToolpath(group,moves,progressIndex=-1){
    if(!Array.isArray(moves)||!moves.length)return;
    const positions=[],colors=[];
    const rapidColor=new THREE.Color(0x5ec2e8);
    const cutColor=new THREE.Color(0xff8a36);
    const overlapColor=new THREE.Color(0xff5c5c);
    const doneColor=new THREE.Color(0x34d399);
    for(let idx=0;idx<moves.length;idx++){
      const m=moves[idx];
      const pts=Array.isArray(m.sampled_plate_mm)&&m.sampled_plate_mm.length>=2
        ? m.sampled_plate_mm
        : (m.start_plate_mm&&m.end_plate_mm?[m.start_plate_mm,m.end_plate_mm]:null);
      if(!pts)continue;
      const isRapid=m.motion==='G0'||m.motion==='G00';
      const color=m.possible_overlaps?.length
        ? overlapColor
        : (progressIndex>=0&&idx<progressIndex ? doneColor : (isRapid ? rapidColor : cutColor));
      for(let i=0;i<pts.length-1;i++){
        const a=pts[i],b=pts[i+1];
        if(!a||!b)continue;
        positions.push(a[0],a[1],a[2],b[0],b[1],b[2]);
        colors.push(color.r,color.g,color.b,color.r,color.g,color.b);
      }
    }
    if(positions.length){
      const geo=new THREE.BufferGeometry();
      geo.setAttribute('position',new THREE.Float32BufferAttribute(positions,3));
      geo.setAttribute('color',new THREE.Float32BufferAttribute(colors,3));
      group.add(new THREE.LineSegments(geo,new THREE.LineBasicMaterial({vertexColors:true,depthTest:false})));
    }
  }
  function drawToolpath(moves,progressIndex=-1){clear(programGroup);addToolpath(programGroup,moves,progressIndex);render()}
  function plan(p){clear(planGroup);clear(fitGroup);if(p){for(const path of p.paths||[]){if(path.kind!=='search')line(planGroup,[path.start,path.end],0x6b919d,.35)}for(const contact of p.contacts||[]){line(planGroup,[contact.start,contact.end],0x87c9e5);const dot=new THREE.Mesh(new THREE.SphereGeometry(1.8,12,8),mat(0x64e3a4,0));dot.position.set(...(contact.contact||contact.expected||contact.end));planGroup.add(dot)}}render()}
  function measurement(m){plan(m);if(m?.preview_stock){const s=m.preview_stock,g=new THREE.Group();g.position.set(...s.pose.position);g.rotation.z=s.pose.yaw_degrees*Math.PI/180;const geo=new THREE.BoxGeometry(...s.size);const mesh=new THREE.LineSegments(new THREE.EdgesGeometry(geo),new THREE.LineBasicMaterial({color:0x75dbed,depthTest:false}));geo.dispose();mesh.position.z=s.size[2]/2;g.add(mesh);fitGroup.add(g);text(g,'SIMULATED FIT',[0,0,s.size[2]+15],'#9cdef0',14)}render()}
  function preflight(p){clear(programGroup);if(p?.plate_bounds){const {min,max}=p.plate_bounds,geo=new THREE.BoxGeometry(...max.map((v,i)=>Math.max(v-min[i],.05))),mesh=new THREE.LineSegments(new THREE.EdgesGeometry(geo),new THREE.LineBasicMaterial({color:0xeb995f,depthTest:false}));geo.dispose();mesh.position.set(...min.map((v,i)=>(v+max[i])/2));programGroup.add(mesh)}if(p?.move_clearance)addToolpath(programGroup,p.move_clearance.checked_moves);render()}
  function showModel(meshes){if(modelGroup){disposeObject(modelGroup);scene.remove(modelGroup);modelGroup=null}if(!meshes){world.visible=true;holeGroup.visible=true;planGroup.visible=true;fitGroup.visible=true;programGroup.visible=true;spindleGroup.visible=true;if(setup)target.set(setup.plate.size[0]/2,setup.plate.size[1]/2,20);view(currentView);return}
    world.visible=false;holeGroup.visible=false;planGroup.visible=false;fitGroup.visible=false;programGroup.visible=false;spindleGroup.visible=false;modelGroup=new THREE.Group();scene.add(modelGroup);
    for(const m of meshes){const g=new THREE.BufferGeometry();g.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));g.setIndex(m.indices);g.computeVertexNormals();const mesh=new THREE.Mesh(g,mat(m.color?new THREE.Color(...m.color):0x9baea3));modelGroup.add(mesh)}
    const bounds=new THREE.Box3().setFromObject(modelGroup);bounds.getCenter(target);view('perspective');const span=bounds.getSize(new THREE.Vector3()).length();camera.position.copy(target).add(new THREE.Vector3(.7,-.9,.8).multiplyScalar(span));controls.update();render();
  }
  function drawHoles(){clear(holeGroup);if(!setup)return;const used=new Map();for(const m of mountStatuses){if(!m.mounted)continue;for(const id of [...m.bolt_holes,...m.pin_holes])if(id)used.set(id,m.valid?0xff8a36:0xff8480)}
    for(const h of fixtures.holes){const color=used.get(h.id);if(!holeCallback&&!color)continue;const ring=new THREE.Mesh(new THREE.RingGeometry(color?3.5:2.8,color?4.4:3.3,24),new THREE.MeshBasicMaterial({color:color||0x8d8d92,transparent:true,opacity:color?1:.65,depthTest:false}));ring.position.set(h.position[0],h.position[1],setup.plate.size[2]+.2);holeGroup.add(ring)}
  }
  const raycaster=new THREE.Raycaster();
  function pick(event){if(!setup||!holeCallback||modelGroup)return null;const rect=renderer.domElement.getBoundingClientRect();raycaster.setFromCamera(new THREE.Vector2((event.clientX-rect.left)/rect.width*2-1,1-(event.clientY-rect.top)/rect.height*2),camera);const point=new THREE.Vector3();if(!raycaster.ray.intersectPlane(new THREE.Plane(new THREE.Vector3(0,0,1),-setup.plate.size[2]),point))return null;let nearest=null,d=6;for(const h of fixtures.holes){const distance=Math.hypot(point.x-h.position[0],point.y-h.position[1]);if(distance<d){nearest=h;d=distance}}return nearest}
  renderer.domElement.addEventListener('pointerdown',e=>{pointerStart=e.button===0?[e.clientX,e.clientY]:null});
  renderer.domElement.addEventListener('pointerup',e=>{if(!pointerStart||Math.hypot(e.clientX-pointerStart[0],e.clientY-pointerStart[1])>5)return;const h=pick(e);if(h)holeCallback(h);pointerStart=null});
  renderer.domElement.addEventListener('pointermove',e=>{const h=pick(e);renderer.domElement.style.cursor=h?'crosshair':'auto';renderer.domElement.title=h?`${h.id} · ${h.position[0]}, ${h.position[1]} mm`:''});
  view('perspective');const observer=new ResizeObserver(resize);observer.observe(host);
  return {update,view,plan,measurement,preflight,drawToolpath,setSpindlePosition,showModel,setMounts(data){mountStatuses=data;drawHoles();render()},pickHoles(callback){holeCallback=callback;host.dataset.picking=String(!!callback);if(!callback){renderer.domElement.style.cursor='auto';renderer.domElement.title='';pointerStart=null}drawHoles();render()},setInsertModel(data){insertModel=data;if(setup)update(setup)},setViseModel(data){viseModel=data;if(setup)update(setup)},setPlateModel(data){plateModel=data;if(setup)update(setup)},dispose(){observer.disconnect();controls.dispose();clear(world);clear(planGroup);clear(fitGroup);clear(programGroup);clear(spindleGroup);clear(holeGroup);spindleRig=null;if(modelGroup)disposeObject(modelGroup);renderer.dispose();renderer.domElement.remove();labelLayer.remove()}};
}

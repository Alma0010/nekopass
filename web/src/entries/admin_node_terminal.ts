import { mount } from '../mount'
import Page from '../WebTerminal.vue'
mount(Page,{id:Number(location.pathname.split('/')[3])})

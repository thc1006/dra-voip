/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

/*
 * Prints the settings the image's pjsua takes from its arguments: those its
 * "dc" command logs, then the jitter buffer fields of its media config as
 * jbmain.c sets them. Linked with pjsua's objects but main.o.
 */
#include <stdio.h>
#include "pjsua_app_common.h"

#define JBMAIN_NO_MAIN
#include "jbmain.c"

int main(int argc, char *argv[])
{
    static char buf[PJSUA_APP_SETTINGS_SIZE];
    struct jb_args jb = JB_ARGS_NONE;
    pjsua_media_config *m = &app_config.media_cfg;
    pj_str_t uri;
    int len;

    if (!jb_take_args(&argc, argv, &jb))
        return 1;
    pj_log_set_level(1);
    if (pjsua_create() != PJ_SUCCESS)
        return 1;
    app_config.pool = pjsua_pool_create("settings_dump", 1000, 1000);
    if (load_config(argc, argv, &uri) != PJ_SUCCESS || !jb_set(&jb, m))
        return 1;
    len = write_settings(&app_config, buf, sizeof(buf));
    if (len < 1)
        return 1;
    fwrite(buf, 1, len, stdout);
    printf("jb_init %d\njb_min_pre %d\njb_max_pre %d\njb_max %d\njb_discard_algo %d\n",
           m->jb_init, m->jb_min_pre, m->jb_max_pre, m->jb_max,
           (int)m->jb_discard_algo);
    return 0;
}
